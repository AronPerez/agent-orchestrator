package decision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync/ledgertest"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
	"github.com/aoagents/agent-orchestrator/backend/internal/workspacesnapshot"
)

type deliveredMessage struct {
	session domain.SessionID
	text    string
	entryID string
	at      time.Time
}

type fakeDecisionMessenger struct {
	messages []deliveredMessage
	attempts []domain.SessionID
	errs     map[domain.SessionID]error
	// before runs as a send starts, ahead of the error lookup.
	before func(domain.SessionID)
}

func (m *fakeDecisionMessenger) DeliverAsPerson(_ context.Context, id domain.SessionID, message, deliveryID string, at time.Time) error {
	m.attempts = append(m.attempts, id)
	if m.before != nil {
		m.before(id)
	}
	if err := m.errs[id]; err != nil {
		delete(m.errs, id)
		return err
	}
	m.messages = append(m.messages, deliveredMessage{session: id, text: message, entryID: deliveryID, at: at})
	return nil
}

type blockingDecisionMessenger struct {
	*fakeDecisionMessenger
	block              domain.SessionID
	started            chan struct{}
	release            chan struct{}
	timeoutUnconfirmed bool
}

type endingDecisionMessenger struct {
	*fakeDecisionMessenger
	owner   domain.SessionID
	started chan struct{}
	release chan struct{}
}

type conflictingDecisionMessenger struct {
	*fakeDecisionMessenger
	started  chan struct{}
	release  chan struct{}
	attempts int
}

func (m *conflictingDecisionMessenger) DeliverAsPerson(ctx context.Context, id domain.SessionID, message, deliveryID string, at time.Time) error {
	m.attempts++
	if m.attempts == 1 {
		close(m.started)
		<-m.release
		return domain.ErrClientMessageConflict
	}
	return m.fakeDecisionMessenger.DeliverAsPerson(ctx, id, message, deliveryID, at)
}

func (m *endingDecisionMessenger) DeliverAsPerson(ctx context.Context, id domain.SessionID, message, deliveryID string, at time.Time) error {
	if id == m.owner {
		m.owner = ""
		close(m.started)
		<-m.release
		return ErrSessionEnded
	}
	return m.fakeDecisionMessenger.DeliverAsPerson(ctx, id, message, deliveryID, at)
}

type unconfirmedDecisionMessenger struct {
	*fakeDecisionMessenger
	unconfirmed domain.SessionID
}

func (m *unconfirmedDecisionMessenger) DeliverAsPerson(ctx context.Context, id domain.SessionID, message, deliveryID string, at time.Time) error {
	if err := m.fakeDecisionMessenger.DeliverAsPerson(ctx, id, message, deliveryID, at); err != nil {
		return err
	}
	if id == m.unconfirmed {
		return fmt.Errorf("confirmation lost after write: %w", ports.ErrDeliveryUnconfirmed)
	}
	return nil
}

func (m *blockingDecisionMessenger) DeliverAsPerson(ctx context.Context, id domain.SessionID, message, deliveryID string, at time.Time) error {
	if id == m.block {
		m.started <- struct{}{}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-m.release:
			if m.timeoutUnconfirmed {
				return fmt.Errorf("%w: %w", ports.ErrDeliveryUnconfirmed, context.DeadlineExceeded)
			}
		}
	}
	return m.fakeDecisionMessenger.DeliverAsPerson(ctx, id, message, deliveryID, at)
}

type failingAppendStore struct {
	DeliveryStore
	fail bool
}

type changingEntriesStore struct {
	DeliveryStore
	change func()
}

type observingEntriesStore struct {
	DeliveryStore
	read chan struct{}
}

func (s *observingEntriesStore) ListDecisionEntries(ctx context.Context, id string) ([]domain.DecisionEntry, error) {
	select {
	case s.read <- struct{}{}:
	default:
	}
	return s.DeliveryStore.ListDecisionEntries(ctx, id)
}

func (s *changingEntriesStore) ListDecisionEntries(ctx context.Context, id string) ([]domain.DecisionEntry, error) {
	if s.change != nil {
		change := s.change
		s.change = nil
		change()
	}
	return s.DeliveryStore.ListDecisionEntries(ctx, id)
}

func (s *failingAppendStore) AppendDecisionEntry(ctx context.Context, entry domain.DecisionEntry, at time.Time) (domain.DecisionEntry, domain.DecisionCall, error) {
	if s.fail && entry.Kind == domain.DecisionKindDelivered {
		s.fail = false
		return domain.DecisionEntry{}, domain.DecisionCall{}, errors.New("recording interrupted")
	}
	return s.DeliveryStore.AppendDecisionEntry(ctx, entry, at)
}

func TestDelivererSendsEachAnswerOnce(t *testing.T) {
	fixture := newDecisionService(t)
	messenger := newFakeDecisionMessenger()
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
	call := answeredCall(t, fixture, fixture.w1)

	pending, err := deliverer.RunDue(context.Background())
	if err != nil || pending != 0 || len(messenger.messages) != 1 {
		t.Fatalf("RunDue() pending=%d messages=%d err=%v", pending, len(messenger.messages), err)
	}
	if got := messenger.messages[0]; got.session != fixture.w1 || got.text != DeliveryMessage(call, NoHandover) {
		t.Fatalf("message = %+v", got)
	}
	stored := getDecisionCall(t, fixture, call.ID)
	if stored.Delivery != domain.DecisionDeliverySent || stored.DeliveredTo != fixture.w1 || stored.DeliveredFallback {
		t.Fatalf("stored call = %+v", stored)
	}
	entries, err := fixture.store.ListDecisionEntries(context.Background(), call.ID)
	if err != nil {
		t.Fatal(err)
	}
	last := entries[len(entries)-1]
	if last.Kind != domain.DecisionKindDelivered || last.AuthorKind != domain.DecisionAuthorSystem || last.Origin != "h_a" {
		t.Fatalf("last entry = %+v", last)
	}

	if pending, err = deliverer.RunDue(context.Background()); err != nil || pending != 0 || len(messenger.messages) != 1 {
		t.Fatalf("restart RunDue() pending=%d messages=%d err=%v", pending, len(messenger.messages), err)
	}
	changed, err := fixture.service.Answer(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, call.ID, AnswerInput{
		Choice: domain.DecisionChoiceOption, Option: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if pending, err = deliverer.RunDue(context.Background()); err != nil || pending != 0 || len(messenger.messages) != 2 {
		t.Fatalf("changed RunDue() pending=%d messages=%d err=%v", pending, len(messenger.messages), err)
	}
	if !strings.HasPrefix(messenger.messages[1].text, "Changed decision on your call") || messenger.messages[1].text != DeliveryMessage(changed, NoHandover) {
		t.Fatalf("changed message = %q", messenger.messages[1].text)
	}
}

func TestDelivererSkipsAnOlderSyncedAnswer(t *testing.T) {
	ctx := context.Background()
	fixture := newDecisionService(t)
	messenger := newFakeDecisionMessenger()
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
	standing := answeredCall(t, fixture, fixture.w1)
	if pending, err := deliverer.RunDue(ctx); err != nil || pending != 0 || len(messenger.messages) != 1 {
		t.Fatalf("first delivery: pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}

	raw, err := json.Marshal(domain.DecisionAnsweredPayload{Choice: domain.DecisionChoiceOption, Option: 2})
	if err != nil {
		t.Fatal(err)
	}
	earlier := standing.AnsweredAt.Add(-500 * time.Millisecond)
	result, err := fixture.store.ApplyDecisionEntries(ctx, "h_b", []domain.DecisionEntry{{
		ID: "dent_older", Origin: "h_b", OriginSeq: 1,
		Stamp:  domain.DecisionStamp{WallMS: earlier.UnixMilli()},
		CallID: standing.ID, Kind: domain.DecisionKindAnswered, Payload: raw,
		WrittenAt: earlier, AuthorKind: domain.DecisionAuthorPerson, AuthorSurface: domain.RequestSurfaceCLI,
	}}, earlier)
	if err != nil || result.Applied != 1 {
		t.Fatalf("apply: %+v err=%v", result, err)
	}
	other := answeredCall(t, fixture, fixture.w2)
	for range 2 {
		if pending, err := deliverer.RunDue(ctx); err != nil || pending != 0 {
			t.Fatalf("delivery: pending=%d err=%v", pending, err)
		}
	}
	if len(messenger.messages) != 2 || len(messenger.attempts) != 2 {
		t.Fatalf("messages=%+v attempts=%v", messenger.messages, messenger.attempts)
	}
	for i, want := range []domain.DecisionCall{standing, other} {
		if got := messenger.messages[i]; got.session != want.Raised.OwnerSessionID || got.entryID != want.StandingEntryID || got.text != DeliveryMessage(want, NoHandover) {
			t.Fatalf("message[%d]=%+v", i, got)
		}
	}
	stored := getDecisionCall(t, fixture, standing.ID)
	if stored.Option != 1 || stored.StandingEntryID != standing.StandingEntryID || stored.Delivery != domain.DecisionDeliverySent {
		t.Fatalf("standing call=%+v", stored)
	}
	entries, err := fixture.store.ListDecisionEntries(ctx, standing.ID)
	if err != nil {
		t.Fatal(err)
	}
	statuses := make(map[string]string)
	for _, entry := range entries {
		if entry.Kind != domain.DecisionKindDelivered {
			continue
		}
		var payload domain.DecisionDeliveredPayload
		if err := json.Unmarshal(entry.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		statuses[payload.ForEntry] = payload.Status
	}
	if len(statuses) != 2 || statuses["dent_older"] != domain.DecisionDeliveredSuperseded || statuses[standing.StandingEntryID] != domain.DecisionDeliveredSent {
		t.Fatalf("delivery statuses=%v", statuses)
	}
}

func TestDelivererContinuesAfterAnUndecodableSyncedAnswer(t *testing.T) {
	ctx := context.Background()
	fixture := newDecisionService(t)
	messenger := newFakeDecisionMessenger()
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
	call := raiseDecision(t, fixture, fixture.w1)
	later := call.RaisedAt.Add(time.Second)
	result, err := fixture.store.ApplyDecisionEntries(ctx, "h_b", []domain.DecisionEntry{{
		ID: "dent_undecodable", Origin: "h_b", OriginSeq: 1,
		Stamp:  domain.DecisionStamp{WallMS: later.UnixMilli()},
		CallID: call.ID, Kind: domain.DecisionKindAnswered, Payload: []byte(`{"choice":"option","option":"2"}`),
		WrittenAt: later, AuthorKind: domain.DecisionAuthorPerson, AuthorSurface: domain.RequestSurfaceCLI,
	}}, later)
	if err != nil || result.Applied != 1 {
		t.Fatalf("apply: %+v err=%v", result, err)
	}
	other := answeredCall(t, fixture, fixture.w2)
	for range 2 {
		if pending, err := deliverer.RunDue(ctx); err != nil || pending != 0 {
			t.Fatalf("delivery: pending=%d err=%v", pending, err)
		}
	}
	if len(messenger.messages) != 1 || len(messenger.attempts) != 1 || messenger.attempts[0] != fixture.w2 {
		t.Fatalf("messages=%+v attempts=%v", messenger.messages, messenger.attempts)
	}
	if got := messenger.messages[0]; got.session != fixture.w2 || got.entryID != other.StandingEntryID || got.text != DeliveryMessage(other, NoHandover) {
		t.Fatalf("message=%+v", got)
	}
	if stored := getDecisionCall(t, fixture, call.ID); stored.StandingEntryID != "" || stored.State != domain.DecisionStateNeedsYou {
		t.Fatalf("undecodable answer changed standing call=%+v", stored)
	}
	if stored := getDecisionCall(t, fixture, other.ID); stored.StandingEntryID != other.StandingEntryID || stored.Delivery != domain.DecisionDeliverySent {
		t.Fatalf("unrelated standing call=%+v", stored)
	}
}

func TestDelivererDeliversADismissal(t *testing.T) {
	fixture := newDecisionService(t)
	call := raiseDecision(t, fixture, fixture.w1)
	dismissed, err := fixture.service.Dismiss(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, call.ID, "Not enough to go on")
	if err != nil {
		t.Fatal(err)
	}
	messenger := newFakeDecisionMessenger()
	pending, err := newTestDeliverer(fixture.store, messenger, "h_a").RunDue(context.Background())
	if err != nil || pending != 0 || len(messenger.messages) != 1 || !strings.HasPrefix(messenger.messages[0].text, "I dismissed your call") || messenger.messages[0].text != DeliveryMessage(dismissed, NoHandover) {
		t.Fatalf("pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
}

func TestDelivererFallsBackToTheOrchestrator(t *testing.T) {
	fixture := newDecisionService(t)
	ended := answeredCall(t, fixture, fixture.w1)
	refused := answeredCall(t, fixture, fixture.w2)
	terminateDecisionSession(t, fixture, fixture.w1)
	messenger := newFakeDecisionMessenger()
	messenger.errs[fixture.w2] = fmt.Errorf("%w: agent exited", ErrSessionEnded)

	pending, err := newTestDeliverer(fixture.store, messenger, "h_a").RunDue(context.Background())
	if err != nil || pending != 0 || len(messenger.messages) != 2 {
		t.Fatalf("RunDue() pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	for _, sent := range messenger.messages {
		if sent.session != fixture.orch || !strings.HasPrefix(sent.text, "Decision on a call raised by") {
			t.Fatalf("fallback message = %+v", sent)
		}
	}
	for _, call := range []domain.DecisionCall{ended, refused} {
		stored := getDecisionCall(t, fixture, call.ID)
		if stored.Delivery != domain.DecisionDeliverySent || stored.DeliveredTo != fixture.orch || !stored.DeliveredFallback {
			t.Fatalf("stored fallback = %+v", stored)
		}
	}
}

func TestDelivererRecordsThatNoSessionCanTakeIt(t *testing.T) {
	fixture := newDecisionService(t)
	projectCall := answeredCall(t, fixture, fixture.w1)
	looseCall := answeredCall(t, fixture, fixture.loose)
	for _, session := range []domain.SessionID{fixture.w1, fixture.loose, fixture.orch} {
		terminateDecisionSession(t, fixture, session)
	}
	messenger := newFakeDecisionMessenger()
	pending, err := newTestDeliverer(fixture.store, messenger, "h_a").RunDue(context.Background())
	if err != nil || pending != 0 || len(messenger.messages) != 0 {
		t.Fatalf("RunDue() pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	for _, call := range []domain.DecisionCall{projectCall, looseCall} {
		if stored := getDecisionCall(t, fixture, call.ID); stored.Delivery != domain.DecisionDeliveryNoSession {
			t.Fatalf("stored no-session = %+v", stored)
		}
	}
}

// An owner that has stopped but is not terminated can come back, so with nobody
// else to take the answer it stays pending instead of being recorded as lost.
func TestDelivererKeepsTheAnswerWhileItsOnlyRecipientIsStopped(t *testing.T) {
	for name, owner := range map[string]func(decisionServiceFixture) domain.SessionID{
		"the project orchestrator":    func(f decisionServiceFixture) domain.SessionID { return f.orch },
		"a session without a project": func(f decisionServiceFixture) domain.SessionID { return f.loose },
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newDecisionService(t)
			id := owner(fixture)
			call := answeredCall(t, fixture, id)
			messenger := newFakeDecisionMessenger()
			deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
			for range 2 {
				messenger.errs[id] = fmt.Errorf("%w: agent exited", ErrSessionEnded)
				pending, err := deliverer.RunDue(context.Background())
				if err != nil || pending != 1 || len(messenger.messages) != 0 {
					t.Fatalf("stopped RunDue() pending=%d messages=%+v err=%v", pending, messenger.messages, err)
				}
				if got := getDecisionCall(t, fixture, call.ID).Delivery; got != domain.DecisionDeliveryPending {
					t.Fatalf("delivery while stopped = %q, want pending", got)
				}
			}

			pending, err := deliverer.RunDue(context.Background())
			if err != nil || pending != 0 || len(messenger.messages) != 1 || messenger.messages[0].session != id {
				t.Fatalf("restarted RunDue() pending=%d messages=%+v err=%v", pending, messenger.messages, err)
			}
			stored := getDecisionCall(t, fixture, call.ID)
			if stored.Delivery != domain.DecisionDeliverySent || stored.DeliveredTo != id || stored.DeliveredFallback {
				t.Fatalf("stored call = %+v", stored)
			}
		})
	}
}

func TestDelivererKeepsTheAnswerWhileOwnerAndOrchestratorAreStopped(t *testing.T) {
	fixture := newDecisionService(t)
	call := answeredCall(t, fixture, fixture.w1)
	messenger := newFakeDecisionMessenger()
	messenger.errs[fixture.w1] = fmt.Errorf("%w: agent exited", ErrSessionEnded)
	messenger.errs[fixture.orch] = fmt.Errorf("%w: agent exited", ErrSessionEnded)
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")

	pending, err := deliverer.RunDue(context.Background())
	if err != nil || pending != 1 || len(messenger.messages) != 0 || getDecisionCall(t, fixture, call.ID).Delivery != domain.DecisionDeliveryPending {
		t.Fatalf("stopped RunDue() pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	pending, err = deliverer.RunDue(context.Background())
	if err != nil || pending != 0 || len(messenger.messages) != 1 || messenger.messages[0].session != fixture.w1 {
		t.Fatalf("restarted RunDue() pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
}

// A restart or an account move leaves the orchestrator exited, not terminated,
// for a moment. With the owner gone, the answer waits for it.
func TestDelivererWaitsForAStoppedFallbackOrchestrator(t *testing.T) {
	for name, stopsDuringSend := range map[string]bool{"stopped when the answer is due": false, "stops after it was picked": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			fixture := newDecisionService(t)
			call := answeredCall(t, fixture, fixture.w1)
			terminateDecisionSession(t, fixture, fixture.w1)
			messenger := newFakeDecisionMessenger()
			var logs bytes.Buffer
			deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
			deliverer.log = slog.New(slog.NewTextHandler(&logs, nil))
			if stopsDuringSend {
				messenger.before = func(id domain.SessionID) {
					messenger.before = nil
					setDecisionSessionActivity(t, fixture, id, domain.ActivityExited)
					messenger.errs[id] = fmt.Errorf("%w: agent exited", ErrSessionEnded)
				}
			} else {
				setDecisionSessionActivity(t, fixture, fixture.orch, domain.ActivityExited)
			}
			before, err := fixture.store.ListDecisionEntries(ctx, call.ID)
			if err != nil {
				t.Fatal(err)
			}
			for range 3 {
				pending, err := deliverer.RunDue(ctx)
				if err != nil || pending != 1 || len(messenger.messages) != 0 {
					t.Fatalf("stopped RunDue() pending=%d messages=%+v err=%v", pending, messenger.messages, err)
				}
			}
			if after, err := fixture.store.ListDecisionEntries(ctx, call.ID); err != nil || len(after) != len(before) {
				t.Fatalf("entries while stopped = %d, want %d, err=%v", len(after), len(before), err)
			}
			if got := logs.String(); strings.Count(got, "decision answer waits for the stopped project orchestrator") != 1 ||
				!strings.Contains(got, "session="+string(fixture.orch)) || strings.Contains(got, "waits for its stopped session") {
				t.Fatalf("want one line naming the orchestrator:\n%s", got)
			}

			setDecisionSessionActivity(t, fixture, fixture.orch, domain.ActivityIdle)
			for _, want := range []string{"restarted", "next"} {
				pending, err := deliverer.RunDue(ctx)
				if err != nil || pending != 0 || len(messenger.messages) != 1 || messenger.messages[0].session != fixture.orch {
					t.Fatalf("%s RunDue() pending=%d messages=%+v err=%v", want, pending, messenger.messages, err)
				}
			}
			stored := getDecisionCall(t, fixture, call.ID)
			if stored.Delivery != domain.DecisionDeliverySent || stored.DeliveredTo != fixture.orch || !stored.DeliveredFallback {
				t.Fatalf("stored call = %+v", stored)
			}
		})
	}
}

// failingSessionsStore fails one of the session list reads.
type failingSessionsStore struct {
	DeliveryStore
	reads, failAt int
}

func (s *failingSessionsStore) ListSessions(ctx context.Context, project domain.ProjectID) ([]domain.SessionRecord, error) {
	s.reads++
	if s.reads == s.failAt {
		return nil, errors.New("sessions unavailable")
	}
	return s.DeliveryStore.ListSessions(ctx, project)
}

func TestDelivererChecksTheFallbackOrchestratorAgainAfterItRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		terminate bool
		failAt    int
		pending   int
		delivery  domain.DecisionDeliveryState
	}{
		"terminated meanwhile": {terminate: true, delivery: domain.DecisionDeliveryNoSession},
		"cannot be read":       {failAt: 2, pending: 1, delivery: domain.DecisionDeliveryPending},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newDecisionService(t)
			call := answeredCall(t, fixture, fixture.w1)
			terminateDecisionSession(t, fixture, fixture.w1)
			messenger := newFakeDecisionMessenger()
			messenger.errs[fixture.orch] = fmt.Errorf("%w: agent exited", ErrSessionEnded)
			if tc.terminate {
				messenger.before = func(id domain.SessionID) { terminateDecisionSession(t, fixture, id) }
			}
			store := &failingSessionsStore{DeliveryStore: fixture.store, failAt: tc.failAt}
			pending, err := newTestDeliverer(store, messenger, "h_a").RunDue(context.Background())
			if err != nil || pending != tc.pending || len(messenger.messages) != 0 {
				t.Fatalf("RunDue() pending=%d messages=%+v err=%v", pending, messenger.messages, err)
			}
			if got := getDecisionCall(t, fixture, call.ID).Delivery; got != tc.delivery {
				t.Fatalf("delivery = %q, want %q", got, tc.delivery)
			}
		})
	}
}

type readHookStore struct {
	DeliveryStore
	afterRead func()
}

func (s readHookStore) ListSessions(ctx context.Context, project domain.ProjectID) ([]domain.SessionRecord, error) {
	sessions, err := s.DeliveryStore.ListSessions(ctx, project)
	s.afterRead()
	return sessions, err
}

func TestDelivererKeepsTheAnswerWhenAStartFinishesDuringTheRead(t *testing.T) {
	fixture := newDecisionService(t)
	call := answeredCall(t, fixture, fixture.w1)
	terminateDecisionSession(t, fixture, fixture.w1)
	terminateDecisionSession(t, fixture, fixture.orch)
	starts := 0
	deliverer := newTestDeliverer(readHookStore{DeliveryStore: fixture.store, afterRead: func() { starts++ }}, newFakeDecisionMessenger(), "h_a")
	deliverer.watchStart = func(domain.ProjectID) func() bool {
		before := starts
		return func() bool { return starts != before }
	}
	pending, err := deliverer.RunDue(context.Background())
	if err != nil || pending != 1 {
		t.Fatalf("RunDue() = %d, %v, want the answer kept", pending, err)
	}
	if got := getDecisionCall(t, fixture, call.ID).Delivery; got != domain.DecisionDeliveryPending {
		t.Fatalf("delivery = %q", got)
	}
}

func TestDelivererDoesNotSendClosedWaitingAnswer(t *testing.T) {
	for _, state := range []string{"finished", "retired", "unretired"} {
		t.Run(state, func(t *testing.T) {
			ctx := context.Background()
			fixture := newDecisionService(t)
			call := answeredCall(t, fixture, fixture.orch)
			messenger := newFakeDecisionMessenger()
			deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
			messenger.errs[fixture.orch] = ErrSessionEnded
			if pending, err := deliverer.RunDue(ctx); err != nil || pending != 1 || len(messenger.messages) != 0 {
				t.Fatalf("stopped: pending=%d messages=%d err=%v", pending, len(messenger.messages), err)
			}
			person := Actor{Surface: domain.RequestSurfaceDesktop}
			if _, err := fixture.service.RecordOutcome(ctx, person, call.ID, OutcomeInput{ForEntry: call.StandingEntryID, Text: "Done by hand"}); err != nil {
				t.Fatal(err)
			}
			if state != "finished" {
				if _, err := fixture.service.Retire(ctx, person, call.ID, true); err != nil {
					t.Fatal(err)
				}
			}
			if state == "unretired" {
				if _, err := fixture.service.Retire(ctx, person, call.ID, false); err != nil {
					t.Fatal(err)
				}
			}
			before, err := fixture.store.ListDecisionEntries(ctx, call.ID)
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if pending, err := deliverer.RunDue(ctx); err != nil || pending != 0 || len(messenger.messages) != 0 {
					t.Errorf("resumed: pending=%d messages=%d err=%v", pending, len(messenger.messages), err)
				}
			}
			after, err := fixture.store.ListDecisionEntries(ctx, call.ID)
			if err != nil || len(after) != len(before) || getDecisionCall(t, fixture, call.ID).Delivery != domain.DecisionDeliveryPending {
				t.Errorf("entries=%d/%d delivery=%s err=%v", len(before), len(after), getDecisionCall(t, fixture, call.ID).Delivery, err)
			}
		})
	}
}

func TestDelivererFollowsStandingAnswerOutcome(t *testing.T) {
	ctx := context.Background()
	fixture := newDecisionService(t)
	first := answeredCall(t, fixture, fixture.orch)
	person := Actor{Surface: domain.RequestSurfaceDesktop}
	if _, err := fixture.service.RecordOutcome(ctx, person, first.ID, OutcomeInput{ForEntry: first.StandingEntryID, Text: "Done"}); err != nil {
		t.Fatal(err)
	}
	newer, err := fixture.service.write(ctx, domain.DecisionEntry{CallID: first.ID, Kind: domain.DecisionKindAnswered, AuthorKind: domain.DecisionAuthorPerson}, domain.DecisionAnsweredPayload{Choice: domain.DecisionChoiceOption, Option: 2})
	if err != nil {
		t.Fatal(err)
	}
	messenger := newFakeDecisionMessenger()
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
	if pending, err := deliverer.RunDue(ctx); err != nil || pending != 0 || len(messenger.messages) != 1 || messenger.messages[0].entryID != newer.StandingEntryID {
		t.Fatalf("new answer: pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}

	other := answeredCall(t, fixture, fixture.loose)
	if _, err := fixture.service.write(ctx, domain.DecisionEntry{CallID: other.ID, Kind: domain.DecisionKindOutcome, AuthorKind: domain.DecisionAuthorSystem}, domain.DecisionOutcomePayload{ForEntry: other.StandingEntryID, Text: domain.DecisionSessionEndedOutcome, Reason: domain.DecisionOutcomeSessionEnded}); err != nil {
		t.Fatal(err)
	}
	if pending, err := deliverer.RunDue(ctx); err != nil || pending != 0 || len(messenger.messages) != 2 || messenger.messages[1].entryID != other.StandingEntryID {
		t.Fatalf("system outcome: pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
}

func TestDelivererStopsAfterNewAnswerHasItsOwnOutcome(t *testing.T) {
	ctx := context.Background()
	fixture := newDecisionService(t)
	first := answeredCall(t, fixture, fixture.orch)
	person := Actor{Surface: domain.RequestSurfaceDesktop}
	if _, err := fixture.service.RecordOutcome(ctx, person, first.ID, OutcomeInput{ForEntry: first.StandingEntryID, Text: "First done"}); err != nil {
		t.Fatal(err)
	}
	newer, err := fixture.service.write(ctx, domain.DecisionEntry{CallID: first.ID, Kind: domain.DecisionKindAnswered, AuthorKind: domain.DecisionAuthorPerson}, domain.DecisionAnsweredPayload{Choice: domain.DecisionChoiceOption, Option: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.write(ctx, domain.DecisionEntry{CallID: first.ID, Kind: domain.DecisionKindOutcome, AuthorKind: domain.DecisionAuthorPerson}, domain.DecisionOutcomePayload{ForEntry: newer.StandingEntryID, Text: "Second done"}); err != nil {
		t.Fatal(err)
	}
	messenger := newFakeDecisionMessenger()
	if pending, err := newTestDeliverer(fixture.store, messenger, "h_a").RunDue(ctx); err != nil || pending != 0 || len(messenger.messages) != 0 {
		t.Fatalf("new outcome: pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
}

func TestDelivererDoesNotSendOldAnswerWhenEntriesChange(t *testing.T) {
	ctx := context.Background()
	fixture := newDecisionService(t)
	first := answeredCall(t, fixture, fixture.orch)
	if _, err := fixture.service.RecordOutcome(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, first.ID, OutcomeInput{ForEntry: first.StandingEntryID, Text: "Done"}); err != nil {
		t.Fatal(err)
	}
	var newer domain.DecisionCall
	store := &changingEntriesStore{DeliveryStore: fixture.store, change: func() {
		var err error
		newer, err = fixture.service.write(ctx, domain.DecisionEntry{CallID: first.ID, Kind: domain.DecisionKindAnswered, AuthorKind: domain.DecisionAuthorPerson}, domain.DecisionAnsweredPayload{Choice: domain.DecisionChoiceOption, Option: 2})
		if err != nil {
			t.Fatal(err)
		}
	}}
	messenger := newFakeDecisionMessenger()
	deliverer := newTestDeliverer(store, messenger, "h_a")
	if pending, err := deliverer.RunDue(ctx); err != nil || pending != 1 || len(messenger.messages) != 0 {
		t.Fatalf("changed during read: pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	if pending, err := deliverer.RunDue(ctx); err != nil || pending != 0 || len(messenger.messages) != 1 || messenger.messages[0].entryID != newer.StandingEntryID {
		t.Fatalf("next pass: pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
}

func TestDelivererStopsWhenOutcomeArrivesDuringRead(t *testing.T) {
	ctx := context.Background()
	fixture := newDecisionService(t)
	call := answeredCall(t, fixture, fixture.orch)
	store := &changingEntriesStore{DeliveryStore: fixture.store, change: func() {
		if _, err := fixture.service.RecordOutcome(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, OutcomeInput{ForEntry: call.StandingEntryID, Text: "Done"}); err != nil {
			t.Fatal(err)
		}
	}}
	messenger := newFakeDecisionMessenger()
	if pending, err := newTestDeliverer(store, messenger, "h_a").RunDue(ctx); err != nil || pending != 0 || len(messenger.messages) != 0 {
		t.Fatalf("closed during read: pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	entries, err := fixture.store.ListDecisionEntries(ctx, call.ID)
	if err != nil || len(entries) != 3 || getDecisionCall(t, fixture, call.ID).Delivery != domain.DecisionDeliveryPending {
		t.Fatalf("entries=%d delivery=%s err=%v", len(entries), getDecisionCall(t, fixture, call.ID).Delivery, err)
	}
}

func TestRetirementHoldsNewAnswerUntilUnretired(t *testing.T) {
	ctx := context.Background()
	fixture := newDecisionService(t)
	first := answeredCall(t, fixture, fixture.orch)
	person := Actor{Surface: domain.RequestSurfaceDesktop}
	if _, err := fixture.service.RecordOutcome(ctx, person, first.ID, OutcomeInput{ForEntry: first.StandingEntryID, Text: "Done"}); err != nil {
		t.Fatal(err)
	}
	newer, err := fixture.service.write(ctx, domain.DecisionEntry{CallID: first.ID, Kind: domain.DecisionKindAnswered, AuthorKind: domain.DecisionAuthorPerson}, domain.DecisionAnsweredPayload{Choice: domain.DecisionChoiceOption, Option: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.Retire(ctx, person, first.ID, true); err != nil {
		t.Fatal(err)
	}
	messenger := newFakeDecisionMessenger()
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
	if pending, err := deliverer.RunDue(ctx); err != nil || pending != 0 || len(messenger.messages) != 0 {
		t.Fatalf("retired: pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	if _, err := fixture.service.Retire(ctx, person, first.ID, false); err != nil {
		t.Fatal(err)
	}
	if pending, err := deliverer.RunDue(ctx); err != nil || pending != 0 || len(messenger.messages) != 1 || messenger.messages[0].entryID != newer.StandingEntryID {
		t.Fatalf("unretired: pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
}

func TestFallbackRechecksAnswerAfterOwnerStops(t *testing.T) {
	for _, change := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed=%t", change), func(t *testing.T) {
			ctx := context.Background()
			fixture := newDecisionService(t)
			call := answeredCall(t, fixture, fixture.w1)
			messenger := &endingDecisionMessenger{fakeDecisionMessenger: newFakeDecisionMessenger(), owner: fixture.w1, started: make(chan struct{}), release: make(chan struct{})}
			deliverer := newTestDelivererWithAuthorizer(fixture.store, messenger, "h_a", fixture.service)
			deliverer.mutationGate = fixture.service.mutationGate
			type result struct {
				pending int
				err     error
			}
			done := make(chan result, 1)
			go func() { pending, err := deliverer.RunDue(ctx); done <- result{pending, err} }()
			<-messenger.started
			person := Actor{Surface: domain.RequestSurfaceDesktop}
			type mutationResult struct {
				call domain.DecisionCall
				err  error
			}
			mutation := make(chan mutationResult, 1)
			go func() {
				if change {
					newer, err := fixture.service.Answer(ctx, person, call.ID, AnswerInput{Choice: domain.DecisionChoiceOption, Option: 2})
					mutation <- mutationResult{newer, err}
				} else {
					_, err := fixture.service.RecordOutcome(ctx, person, call.ID, OutcomeInput{ForEntry: call.StandingEntryID, Text: "Done"})
					mutation <- mutationResult{err: err}
				}
			}()
			select {
			case got := <-mutation:
				t.Fatalf("mutation completed during send: %v", got.err)
			case <-time.After(100 * time.Millisecond):
			}
			close(messenger.release)
			mutated := <-mutation
			if mutated.err != nil {
				t.Fatal(mutated.err)
			}
			newer := mutated.call
			before, err := fixture.store.ListDecisionEntries(ctx, call.ID)
			if err != nil {
				t.Fatal(err)
			}
			got := <-done
			after, err := fixture.store.ListDecisionEntries(ctx, call.ID)
			wantPending := 0
			if change {
				wantPending = 1
			}
			if err != nil || got.err != nil || got.pending != wantPending || len(messenger.messages) != 0 || len(after) != len(before) || fixture.service.fallbackOutcomeAllowed(call.ID, call.StandingEntryID, fixture.orch) {
				t.Fatalf("first pass: result=%+v entries=%d/%d messages=%+v err=%v", got, len(before), len(after), messenger.messages, err)
			}
			if change {
				if pending, err := deliverer.RunDue(ctx); err != nil || pending != 0 || len(messenger.messages) != 1 || messenger.messages[0].entryID != newer.StandingEntryID {
					t.Fatalf("next pass: pending=%d messages=%+v err=%v", pending, messenger.messages, err)
				}
			}
		})
	}
}

func TestFallbackRechecksAfterMessageConflict(t *testing.T) {
	for _, state := range []string{"closed", "changed", "open"} {
		t.Run(state, func(t *testing.T) {
			ctx := context.Background()
			fixture := newDecisionService(t)
			call := answeredCall(t, fixture, fixture.w1)
			terminateDecisionSession(t, fixture, fixture.w1)
			messenger := &conflictingDecisionMessenger{fakeDecisionMessenger: newFakeDecisionMessenger(), started: make(chan struct{}), release: make(chan struct{})}
			deliverer := newTestDelivererWithAuthorizer(fixture.store, messenger, "h_a", fixture.service)
			deliverer.mutationGate = fixture.service.mutationGate
			type result struct {
				pending int
				err     error
			}
			done := make(chan result, 1)
			go func() { pending, err := deliverer.RunDue(ctx); done <- result{pending, err} }()
			<-messenger.started
			person := Actor{Surface: domain.RequestSurfaceDesktop}
			mutation := make(chan error, 1)
			if state != "open" {
				go func() {
					var err error
					if state == "closed" {
						_, err = fixture.service.RecordOutcome(ctx, person, call.ID, OutcomeInput{ForEntry: call.StandingEntryID, Text: "Done"})
					} else {
						_, err = fixture.service.Answer(ctx, person, call.ID, AnswerInput{Choice: domain.DecisionChoiceOption, Option: 2})
					}
					mutation <- err
				}()
				select {
				case err := <-mutation:
					t.Fatalf("mutation completed during send: %v", err)
				case <-time.After(100 * time.Millisecond):
				}
			}
			before, err := fixture.store.ListDecisionEntries(ctx, call.ID)
			if err != nil {
				t.Fatal(err)
			}
			close(messenger.release)
			if state != "open" {
				if err := <-mutation; err != nil {
					t.Fatal(err)
				}
				before, err = fixture.store.ListDecisionEntries(ctx, call.ID)
				if err != nil {
					t.Fatal(err)
				}
			}
			got := <-done
			after, err := fixture.store.ListDecisionEntries(ctx, call.ID)
			wantPending, wantAttempts, wantEntries := 0, 1, len(before)
			if state == "changed" {
				wantPending = 1
			}
			if state == "open" {
				wantAttempts, wantEntries = 2, len(before)+1
			}
			if err != nil || got.err != nil || got.pending != wantPending || messenger.attempts != wantAttempts || len(after) != wantEntries {
				t.Fatalf("result=%+v attempts=%d entries=%d/%d err=%v", got, messenger.attempts, len(before), len(after), err)
			}
			if state == "open" && (len(messenger.messages) != 1 || !strings.Contains(messenger.messages[0].text, "busy for 10 minutes")) {
				t.Fatalf("alternate message=%+v", messenger.messages)
			}
		})
	}
}

func TestDeliveryWaitsForOutcomeAlreadyBeingSaved(t *testing.T) {
	ctx := context.Background()
	fixture := newDecisionService(t)
	call := answeredCall(t, fixture, fixture.orch)
	unlock, err := fixture.service.mutationGate.acquire(ctx, decisionMutationKey(call))
	if err != nil {
		t.Fatal(err)
	}
	store := &observingEntriesStore{DeliveryStore: fixture.store, read: make(chan struct{}, 1)}
	messenger := newFakeDecisionMessenger()
	deliverer := newTestDeliverer(store, messenger, "h_a")
	deliverer.mutationGate = fixture.service.mutationGate
	done := make(chan error, 1)
	go func() { _, err := deliverer.RunDue(ctx); done <- err }()
	readEarly := false
	select {
	case <-store.read:
		readEarly = true
	case <-time.After(100 * time.Millisecond):
	}
	_, err = fixture.service.write(ctx, domain.DecisionEntry{CallID: call.ID, Kind: domain.DecisionKindOutcome, AuthorKind: domain.DecisionAuthorPerson}, domain.DecisionOutcomePayload{ForEntry: call.StandingEntryID, Text: "Done"})
	unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil || readEarly || len(messenger.messages) != 0 {
		t.Fatalf("read while outcome locked=%t messages=%+v err=%v", readEarly, messenger.messages, err)
	}
}

func TestResultAnswerCanReachFallbackWithSharedGate(t *testing.T) {
	ctx := context.Background()
	fixture := newDecisionService(t)
	fixture.service.store = &resultTestStore{Store: fixture.store, report: domain.ReportRecord{ID: "rpt_test", SessionID: fixture.w1, State: domain.ReportDone}, latest: domain.SessionDoneReport{ID: "rpt_test"}}
	fixture.service.workspaceSnapshot = func(context.Context, string, []domain.SessionWorktreeRecord) (string, error) { return "v1", nil }
	input := validRaiseInput()
	input.ResultReportID, input.Options = "rpt_test", nil
	call, err := fixture.service.Raise(ctx, Actor{Session: fixture.w1}, input)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fixture.service.Answer(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, AnswerInput{Choice: domain.DecisionChoiceOption, Option: 2})
	if err != nil {
		t.Fatal(err)
	}
	messenger := newFakeDecisionMessenger()
	messenger.errs[fixture.w1] = ErrSessionEnded
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
	deliverer.mutationGate = fixture.service.mutationGate
	deliverer.attemptTimeout = time.Second
	if pending, err := deliverer.RunDue(ctx); err != nil || pending != 0 || len(messenger.messages) != 1 || messenger.messages[0].session != fixture.orch {
		t.Fatalf("fallback: pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
}

func TestDelivererLogsOncePerAnswerThatWaitsForAStoppedOwner(t *testing.T) {
	const waiting = "decision answer waits for its stopped session"
	fixture := newDecisionService(t)
	call := answeredCall(t, fixture, fixture.orch)
	messenger := newFakeDecisionMessenger()
	var logs bytes.Buffer
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
	deliverer.log = slog.New(slog.NewTextHandler(&logs, nil))
	retry := func(passes int) {
		t.Helper()
		for range passes {
			messenger.errs[fixture.orch] = fmt.Errorf("%w: agent exited", ErrSessionEnded)
			if pending, err := deliverer.RunDue(context.Background()); err != nil || pending != 1 {
				t.Fatalf("stopped RunDue() pending=%d err=%v", pending, err)
			}
		}
	}

	retry(3)
	if got := strings.Count(logs.String(), waiting); got != 1 || !strings.Contains(logs.String(), "call="+call.ID) || !strings.Contains(logs.String(), "session="+string(fixture.orch)) {
		t.Fatalf("log lines after three passes = %d, want 1 naming the call and session:\n%s", got, logs.String())
	}

	if _, err := fixture.service.Answer(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, call.ID, AnswerInput{
		Choice: domain.DecisionChoiceOption, Option: 2,
	}); err != nil {
		t.Fatal(err)
	}
	retry(2)
	if got := strings.Count(logs.String(), waiting); got != 2 {
		t.Fatalf("log lines after the answer changed = %d, want one more:\n%s", got, logs.String())
	}

	if pending, err := deliverer.RunDue(context.Background()); err != nil || pending != 0 || len(messenger.messages) != 1 {
		t.Fatalf("resumed RunDue() pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	if _, err := deliverer.RunDue(context.Background()); err != nil || len(deliverer.waits) != 0 {
		t.Fatalf("still remembers %v after delivery, err=%v", deliverer.waits, err)
	}
}

func TestDelivererLogsAPlanApprovalThatWaitsForItsStoppedWorker(t *testing.T) {
	fixture := newDecisionService(t)
	if updated, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.w1, domain.PlanFirstPending); err != nil || !updated {
		t.Fatalf("set plan-first state: updated=%v err=%v", updated, err)
	}
	call := answeredPlanFirstCall(t, fixture, fixture.w1, 1, "")
	messenger := newFakeDecisionMessenger()
	var logs bytes.Buffer
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
	deliverer.log = slog.New(slog.NewTextHandler(&logs, nil))
	for range 2 {
		messenger.errs[fixture.w1] = fmt.Errorf("%w: agent exited", ErrSessionEnded)
		if pending, err := deliverer.RunDue(context.Background()); err != nil || pending != 1 {
			t.Fatalf("stopped RunDue() pending=%d err=%v", pending, err)
		}
	}
	if got := strings.Count(logs.String(), "decision answer waits for its stopped session"); got != 1 || !strings.Contains(logs.String(), "call="+call.ID) {
		t.Fatalf("log lines = %d, want 1:\n%s", got, logs.String())
	}
}

func TestDelivererStopsRetryingOnceTheStoppedOwnerIsTerminated(t *testing.T) {
	fixture := newDecisionService(t)
	call := answeredCall(t, fixture, fixture.orch)
	messenger := newFakeDecisionMessenger()
	messenger.errs[fixture.orch] = fmt.Errorf("%w: agent exited", ErrSessionEnded)
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
	if pending, err := deliverer.RunDue(context.Background()); err != nil || pending != 1 {
		t.Fatalf("stopped RunDue() pending=%d err=%v", pending, err)
	}
	terminateDecisionSession(t, fixture, fixture.orch)
	pending, err := deliverer.RunDue(context.Background())
	if err != nil || pending != 0 || len(messenger.messages) != 0 {
		t.Fatalf("terminated RunDue() pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	if got := getDecisionCall(t, fixture, call.ID).Delivery; got != domain.DecisionDeliveryNoSession {
		t.Fatalf("delivery after termination = %q, want no_session", got)
	}
}

const operationLimitLog = "decision answer no longer waits for a session operation"

type operationDelivery struct {
	t         *testing.T
	fixture   decisionServiceFixture
	messenger *fakeDecisionMessenger
	deliverer *Deliverer
	clock     time.Time
	logs      bytes.Buffer
}

func newOperationDelivery(t *testing.T) *operationDelivery {
	d := &operationDelivery{t: t, fixture: newDecisionService(t), messenger: newFakeDecisionMessenger()}
	// A day after the answers: neither an answer's age nor another machine's clock may count.
	d.clock = time.UnixMilli(5_000_000).UTC().Add(24 * time.Hour)
	d.restart()
	return d
}

func (d *operationDelivery) restart() {
	d.deliverer = newTestDeliverer(d.fixture.store, d.messenger, "h_a")
	d.deliverer.now = func() time.Time { return d.clock }
	d.deliverer.log = slog.New(slog.NewTextHandler(&d.logs, nil))
}

func (d *operationDelivery) pass(wait time.Duration, owner domain.SessionID, ownerErr error, wantPending int) {
	d.t.Helper()
	d.clock = d.clock.Add(wait)
	delete(d.messenger.errs, owner)
	if ownerErr != nil {
		d.messenger.errs[owner] = fmt.Errorf("send failed: %w", ownerErr)
	}
	pending, err := d.deliverer.RunDue(context.Background())
	if err != nil || pending != wantPending {
		d.t.Fatalf("RunDue() pending=%d err=%v, want pending=%d; messages=%+v", pending, err, wantPending, d.messenger.messages)
	}
}

func (d *operationDelivery) wantSentTo(sessions ...domain.SessionID) {
	d.t.Helper()
	got := make([]domain.SessionID, 0, len(d.messenger.messages))
	for _, message := range d.messenger.messages {
		got = append(got, message.session)
	}
	if fmt.Sprint(got) != fmt.Sprint(sessions) {
		d.t.Fatalf("answer sent to %v, want %v", got, sessions)
	}
}

func (d *operationDelivery) wantLimitLogs(want int) {
	d.t.Helper()
	if got := strings.Count(d.logs.String(), operationLimitLog); got != want {
		d.t.Fatalf("limit log lines = %d, want %d:\n%s", got, want, d.logs.String())
	}
}

func TestDelivererFallsBackOnceWhenAnOperationOutlastsTheLimit(t *testing.T) {
	d := newOperationDelivery(t)
	w1, orch := d.fixture.w1, d.fixture.orch
	call := answeredCall(t, d.fixture, w1)

	d.pass(0, w1, ErrSessionBusy, 1)
	d.pass(operationLimit-time.Second, w1, ErrSessionBusy, 1)
	d.wantSentTo()
	d.wantLimitLogs(0)

	d.pass(time.Second, w1, ErrSessionBusy, 0)
	d.wantSentTo(orch)
	d.wantLimitLogs(1)
	if stored := getDecisionCall(t, d.fixture, call.ID); stored.Delivery != domain.DecisionDeliverySent || stored.DeliveredTo != orch || !stored.DeliveredFallback {
		t.Fatalf("stored fallback = %+v", stored)
	}

	d.pass(time.Minute, w1, nil, 0)
	d.restart()
	d.pass(time.Minute, w1, nil, 0)
	d.wantSentTo(orch)
	d.wantLimitLogs(1)
}

func TestDelivererSendsToTheOwnerWhenTheOperationEndsJustBeforeTheLimit(t *testing.T) {
	d := newOperationDelivery(t)
	w1 := d.fixture.w1
	call := answeredCall(t, d.fixture, w1)
	d.pass(0, w1, ErrSessionBusy, 1)
	d.pass(operationLimit-time.Second, w1, nil, 0)
	d.pass(time.Minute, w1, nil, 0)
	d.wantSentTo(w1)
	d.wantLimitLogs(0)
	if stored := getDecisionCall(t, d.fixture, call.ID); stored.DeliveredTo != w1 || stored.DeliveredFallback {
		t.Fatalf("stored call = %+v", stored)
	}
}

func TestDelivererPrefersAnOwnerWhoseOperationEndedAfterTheLimit(t *testing.T) {
	d := newOperationDelivery(t)
	w1 := d.fixture.w1
	answeredCall(t, d.fixture, w1)
	d.pass(0, w1, ErrSessionBusy, 1)
	d.messenger.errs[d.fixture.orch] = errors.New("composer busy")
	d.pass(operationLimit, w1, ErrSessionBusy, 1)
	d.wantLimitLogs(1)
	d.pass(time.Minute, w1, nil, 0)
	d.wantSentTo(w1)
}

func TestDelivererCountsEachOperationFromItsOwnFirstRefusal(t *testing.T) {
	d := newOperationDelivery(t)
	w1, orch := d.fixture.w1, d.fixture.orch
	answeredCall(t, d.fixture, w1)
	d.pass(0, w1, ErrSessionBusy, 1)
	d.pass(operationLimit-time.Second, w1, errors.New("composer busy"), 1)
	d.pass(time.Second, w1, ErrSessionBusy, 1)
	d.pass(operationLimit-time.Second, w1, ErrSessionBusy, 1)
	d.wantSentTo()
	d.wantLimitLogs(0)
	d.pass(time.Second, w1, ErrSessionBusy, 0)
	d.wantSentTo(orch)
	d.wantLimitLogs(1)
}

func TestDelivererCountsAnOperationAgainAfterADaemonRestart(t *testing.T) {
	d := newOperationDelivery(t)
	w1, orch := d.fixture.w1, d.fixture.orch
	answeredCall(t, d.fixture, w1)
	d.pass(0, w1, ErrSessionBusy, 1)
	d.pass(operationLimit-time.Second, w1, ErrSessionBusy, 1)

	d.restart()
	d.pass(time.Hour, w1, ErrSessionBusy, 1)
	d.pass(operationLimit-time.Second, w1, ErrSessionBusy, 1)
	d.wantSentTo()
	d.pass(time.Second, w1, ErrSessionBusy, 0)
	d.wantSentTo(orch)
	d.wantLimitLogs(1)
}

func TestDelivererCountsAChangedAnswerFromItsOwnFirstRefusal(t *testing.T) {
	d := newOperationDelivery(t)
	w1, orch := d.fixture.w1, d.fixture.orch
	call := answeredCall(t, d.fixture, w1)
	d.pass(0, w1, ErrSessionBusy, 1)
	d.pass(operationLimit-time.Second, w1, ErrSessionBusy, 1)
	changed, err := d.fixture.service.Answer(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, call.ID, AnswerInput{
		Choice: domain.DecisionChoiceOption, Option: 2,
	})
	if err != nil {
		t.Fatal(err)
	}

	d.pass(time.Second, w1, ErrSessionBusy, 1)
	d.wantSentTo()
	d.pass(operationLimit, w1, ErrSessionBusy, 0)
	d.wantSentTo(orch)
	if got := d.messenger.messages[0].entryID; got != changed.StandingEntryID {
		t.Fatalf("sent entry %q, want the changed answer %q", got, changed.StandingEntryID)
	}
}

func TestDelivererKeepsAnAnswerPastTheLimitWhenNobodyElseCanTakeIt(t *testing.T) {
	d := newOperationDelivery(t)
	loose := d.fixture.loose
	call := answeredCall(t, d.fixture, loose)
	d.pass(0, loose, ErrSessionBusy, 1)
	d.logs.Reset()
	for range 3 {
		d.pass(operationLimit, loose, ErrSessionBusy, 1)
	}
	d.wantLimitLogs(1)
	if got := strings.Count(d.logs.String(), "\n"); got != 1 {
		t.Fatalf("log lines past the limit = %d, want 1:\n%s", got, d.logs.String())
	}
	if got := getDecisionCall(t, d.fixture, call.ID).Delivery; got != domain.DecisionDeliveryPending {
		t.Fatalf("delivery past the limit = %q, want pending", got)
	}
	d.pass(time.Minute, loose, nil, 0)
	d.wantSentTo(loose)
}

func TestDelivererNeverSendsAPlanApprovalElsewhereWhenAnOperationIsStuck(t *testing.T) {
	d := newOperationDelivery(t)
	w1 := d.fixture.w1
	if updated, err := d.fixture.store.SetSessionPlanFirstState(context.Background(), w1, domain.PlanFirstPending); err != nil || !updated {
		t.Fatalf("set plan-first state: updated=%v err=%v", updated, err)
	}
	call := answeredPlanFirstCall(t, d.fixture, w1, 1, "")
	d.pass(0, w1, ErrSessionBusy, 1)
	d.pass(operationLimit, w1, ErrSessionBusy, 1)
	d.pass(operationLimit, w1, ErrSessionBusy, 1)
	d.wantSentTo()
	d.wantLimitLogs(1)
	if got := getDecisionCall(t, d.fixture, call.ID).Delivery; got != domain.DecisionDeliveryPending {
		t.Fatalf("delivery past the limit = %q, want pending", got)
	}
	d.pass(time.Minute, w1, nil, 0)
	d.wantSentTo(w1)
}

func TestDelivererRetriesAfterAPassingFailure(t *testing.T) {
	fixture := newDecisionService(t)
	call := answeredCall(t, fixture, fixture.w1)
	messenger := newFakeDecisionMessenger()
	messenger.errs[fixture.w1] = errors.New("composer busy")
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")

	pending, err := deliverer.RunDue(context.Background())
	if err != nil || pending != 1 || len(messenger.messages) != 0 || getDecisionCall(t, fixture, call.ID).Delivery != domain.DecisionDeliveryPending {
		t.Fatalf("first RunDue() pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	pending, err = deliverer.RunDue(context.Background())
	if err != nil || pending != 0 || len(messenger.messages) != 1 {
		t.Fatalf("retry RunDue() pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
}

func TestDelivererSendsAgainWhenRecordingFailed(t *testing.T) {
	fixture := newDecisionService(t)
	call := answeredCall(t, fixture, fixture.w1)
	messenger := newFakeDecisionMessenger()
	store := &failingAppendStore{DeliveryStore: fixture.store, fail: true}
	deliverer := newTestDeliverer(store, messenger, "h_a")

	pending, err := deliverer.RunDue(context.Background())
	if err != nil || pending != 1 || len(messenger.messages) != 1 {
		t.Fatalf("first RunDue() pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	pending, err = deliverer.RunDue(context.Background())
	if err != nil || pending != 0 || len(messenger.messages) != 2 || messenger.messages[0].text != messenger.messages[1].text {
		t.Fatalf("retry RunDue() pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	entries, err := fixture.store.ListDecisionEntries(context.Background(), call.ID)
	if err != nil {
		t.Fatal(err)
	}
	delivered := 0
	for _, entry := range entries {
		if entry.Kind == domain.DecisionKindDelivered {
			delivered++
		}
	}
	if delivered != 1 {
		t.Fatalf("delivered entries=%d, want 1", delivered)
	}
}

func TestDelivererTracksAChangedAnswerAfterTheEarlierDeliveryRecordFailed(t *testing.T) {
	fixture := newDecisionService(t)
	first := answeredCall(t, fixture, fixture.w1)
	messenger := newFakeDecisionMessenger()
	store := &failingAppendStore{DeliveryStore: fixture.store, fail: true}
	deliverer := newTestDeliverer(store, messenger, "h_a")

	pending, err := deliverer.RunDue(context.Background())
	if err != nil || pending != 1 || len(messenger.messages) != 1 {
		t.Fatalf("first RunDue() pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	second, err := fixture.service.Answer(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, first.ID, AnswerInput{
		Choice: domain.DecisionChoiceOption, Option: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	pending, err = deliverer.RunDue(context.Background())
	if err != nil || pending != 0 || len(messenger.messages) != 2 {
		t.Fatalf("changed RunDue() pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	if len(messenger.attempts) != 2 || messenger.messages[0].session != fixture.w1 || messenger.messages[0].entryID != first.StandingEntryID ||
		messenger.messages[0].text != DeliveryMessage(first, NoHandover) ||
		messenger.messages[1].session != fixture.w1 || messenger.messages[1].entryID != second.StandingEntryID ||
		messenger.messages[1].text != DeliveryMessage(second, NoHandover) {
		t.Fatalf("messages = %+v", messenger.messages)
	}
	entries, err := fixture.store.ListDecisionEntries(context.Background(), first.ID)
	if err != nil {
		t.Fatal(err)
	}
	delivered := make(map[string]string)
	for _, entry := range entries {
		if entry.Kind != domain.DecisionKindDelivered {
			continue
		}
		var payload domain.DecisionDeliveredPayload
		if json.Unmarshal(entry.Payload, &payload) == nil {
			delivered[payload.ForEntry] = payload.Status
		}
	}
	if delivered[first.StandingEntryID] != domain.DecisionDeliveredSuperseded || delivered[second.StandingEntryID] != domain.DecisionDeliveredSent || len(delivered) != 2 {
		t.Fatalf("delivered entries = %+v", delivered)
	}
}

func TestDelivererUsesDismissalEntryAfterTheCallClosed(t *testing.T) {
	fixture := newDecisionService(t)
	call := raiseDecision(t, fixture, fixture.w1)
	at := time.UnixMilli(4_000_000).UTC()
	for i, fact := range []struct {
		id      string
		kind    domain.DecisionEntryKind
		payload any
		author  domain.DecisionAuthorKind
	}{
		{id: "withdrawn", kind: domain.DecisionKindWithdrawn, payload: struct{}{}, author: domain.DecisionAuthorSession},
		{id: "dismissed", kind: domain.DecisionKindDismissed, payload: domain.DecisionDismissedPayload{Note: "No longer needed."}, author: domain.DecisionAuthorPerson},
	} {
		raw, err := json.Marshal(fact.payload)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = fixture.store.AppendDecisionEntry(context.Background(), domain.DecisionEntry{
			ID: fact.id, Origin: "h_a", CallID: call.ID, Kind: fact.kind, Payload: raw,
			WrittenAt: at.Add(time.Duration(i) * time.Second), AuthorKind: fact.author,
		}, at.Add(time.Duration(i)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
	}
	messenger := newFakeDecisionMessenger()
	pending, err := newTestDeliverer(fixture.store, messenger, "h_a").RunDue(context.Background())
	if err != nil || pending != 0 || len(messenger.messages) != 1 || !strings.HasPrefix(messenger.messages[0].text, "I dismissed your call") {
		t.Fatalf("pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
}

func TestDelivererLetsTheMessengerVerifyAStaleExitBeforeFallback(t *testing.T) {
	fixture := newDecisionService(t)
	call := answeredCall(t, fixture, fixture.w1)
	owner, ok, err := fixture.store.GetSession(context.Background(), fixture.w1)
	if err != nil || !ok {
		t.Fatalf("GetSession() = %+v, %v, %v", owner, ok, err)
	}
	owner.Activity.State = domain.ActivityExited
	if err := fixture.store.UpdateSession(context.Background(), owner); err != nil {
		t.Fatal(err)
	}
	messenger := newFakeDecisionMessenger()
	pending, err := newTestDeliverer(fixture.store, messenger, "h_a").RunDue(context.Background())
	if err != nil || pending != 0 || len(messenger.messages) != 1 || messenger.messages[0].session != fixture.w1 {
		t.Fatalf("stale exit pending=%d messages=%+v attempts=%v err=%v call=%+v", pending, messenger.messages, messenger.attempts, err, call)
	}
}

func TestDelivererFallsBackOnlyAfterTheMessengerConfirmsExit(t *testing.T) {
	fixture := newDecisionService(t)
	call := answeredCall(t, fixture, fixture.w1)
	messenger := newFakeDecisionMessenger()
	messenger.errs[fixture.w1] = errors.New("no live chat controller")
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")

	pending, err := deliverer.RunDue(context.Background())
	if err != nil || pending != 1 || len(messenger.messages) != 0 {
		t.Fatalf("temporary failure pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	owner, ok, err := fixture.store.GetSession(context.Background(), fixture.w1)
	if err != nil || !ok {
		t.Fatalf("GetSession() = %+v, %v, %v", owner, ok, err)
	}
	owner.Activity.State = domain.ActivityExited
	if err := fixture.store.UpdateSession(context.Background(), owner); err != nil {
		t.Fatal(err)
	}
	messenger.errs[fixture.w1] = fmt.Errorf("%w: confirmed stopped", ErrSessionEnded)
	pending, err = deliverer.RunDue(context.Background())
	if err != nil || pending != 0 || len(messenger.messages) != 1 || messenger.messages[0].session != fixture.orch ||
		!strings.HasPrefix(messenger.messages[0].text, "Decision on a call raised by") ||
		len(messenger.attempts) != 3 || messenger.attempts[1] != fixture.w1 || messenger.attempts[2] != fixture.orch {
		t.Fatalf("confirmed exit pending=%d messages=%+v attempts=%v err=%v call=%+v", pending, messenger.messages, messenger.attempts, err, call)
	}
}

func TestDelivererKeepsPlanApprovalPendingWhileWorkerIsStopped(t *testing.T) {
	fixture := newDecisionService(t)
	if updated, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.loose, domain.PlanFirstPending); err != nil || !updated {
		t.Fatalf("set plan-first state: updated=%v err=%v", updated, err)
	}
	call := answeredPlanFirstCall(t, fixture, fixture.loose, 1, "")
	messenger := newFakeDecisionMessenger()
	messenger.errs[fixture.loose] = fmt.Errorf("%w: worker stopped", ErrSessionEnded)
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")

	pending, err := deliverer.RunDue(context.Background())
	if err != nil || pending != 1 || len(messenger.messages) != 0 || getDecisionCall(t, fixture, call.ID).Delivery != domain.DecisionDeliveryPending {
		t.Fatalf("stopped worker pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	record, ok, err := fixture.store.GetSession(context.Background(), fixture.loose)
	if err != nil || !ok || record.PlanFirstState != domain.PlanFirstPending {
		t.Fatalf("stopped worker state=%q ok=%v err=%v", record.PlanFirstState, ok, err)
	}

	pending, err = deliverer.RunDue(context.Background())
	if err != nil || pending != 0 || len(messenger.messages) != 1 || messenger.messages[0].session != fixture.loose {
		t.Fatalf("resumed worker pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	record, ok, err = fixture.store.GetSession(context.Background(), fixture.loose)
	if err != nil || !ok || record.PlanFirstState != domain.PlanFirstApproved {
		t.Fatalf("approved worker state=%q ok=%v err=%v", record.PlanFirstState, ok, err)
	}
}

func TestDelivererKeepsPlanApprovalPendingUntilDeliveryIsConfirmed(t *testing.T) {
	fixture := newDecisionService(t)
	if updated, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.w1, domain.PlanFirstPending); err != nil || !updated {
		t.Fatalf("set plan-first state: updated=%v err=%v", updated, err)
	}
	call := answeredPlanFirstCall(t, fixture, fixture.w1, 1, "")
	messenger := &unconfirmedDecisionMessenger{fakeDecisionMessenger: newFakeDecisionMessenger(), unconfirmed: fixture.w1}

	pending, err := newTestDeliverer(fixture.store, messenger, "h_a").RunDue(context.Background())
	if err != nil || pending != 1 {
		t.Fatalf("unconfirmed delivery pending=%d err=%v", pending, err)
	}
	record, ok, err := fixture.store.GetSession(context.Background(), fixture.w1)
	if err != nil || !ok || record.PlanFirstState != domain.PlanFirstPending {
		t.Fatalf("unconfirmed worker state=%q ok=%v err=%v", record.PlanFirstState, ok, err)
	}
	if got := getDecisionCall(t, fixture, call.ID).Delivery; got != domain.DecisionDeliveryPending {
		t.Fatalf("delivery=%q, want pending", got)
	}
}

func TestDelivererKeepsChangedPlanAnswerForStoppedApprovedWorker(t *testing.T) {
	fixture := newDecisionService(t)
	if updated, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.loose, domain.PlanFirstPending); err != nil || !updated {
		t.Fatalf("set plan-first state: updated=%v err=%v", updated, err)
	}
	call := answeredPlanFirstCall(t, fixture, fixture.loose, 1, "")
	messenger := newFakeDecisionMessenger()
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
	if pending, err := deliverer.RunDue(context.Background()); err != nil || pending != 0 {
		t.Fatalf("deliver approval: pending=%d err=%v", pending, err)
	}

	changed, err := fixture.service.Answer(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, call.ID, AnswerInput{
		Choice: domain.DecisionChoiceOption, Option: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	record, ok, err := fixture.store.GetSession(context.Background(), fixture.loose)
	if err != nil || !ok || record.PlanFirstState != domain.PlanFirstDeclined {
		t.Fatalf("authoritative changed answer state=%q ok=%v err=%v", record.PlanFirstState, ok, err)
	}
	messenger.errs[fixture.loose] = fmt.Errorf("%w: worker stopped", ErrSessionEnded)
	if pending, err := deliverer.RunDue(context.Background()); err != nil || pending != 1 {
		t.Fatalf("stopped changed answer: pending=%d err=%v", pending, err)
	}
	if got := getDecisionCall(t, fixture, call.ID); got.StandingEntryID != changed.StandingEntryID || got.Delivery != domain.DecisionDeliveryPending {
		t.Fatalf("changed call=%+v", got)
	}
	record, ok, err = fixture.store.GetSession(context.Background(), fixture.loose)
	if err != nil || !ok || record.PlanFirstState != domain.PlanFirstDeclined {
		t.Fatalf("stopped worker state=%q ok=%v err=%v", record.PlanFirstState, ok, err)
	}

	if pending, err := deliverer.RunDue(context.Background()); err != nil || pending != 0 {
		t.Fatalf("resumed changed answer: pending=%d err=%v", pending, err)
	}
	record, ok, err = fixture.store.GetSession(context.Background(), fixture.loose)
	if err != nil || !ok || record.PlanFirstState != domain.PlanFirstDeclined {
		t.Fatalf("declined worker state=%q ok=%v err=%v", record.PlanFirstState, ok, err)
	}
}

func TestDelivererSkipsSupersededPlanApprovalWhenWorkerResumes(t *testing.T) {
	fixture := newDecisionService(t)
	if updated, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.loose, domain.PlanFirstPending); err != nil || !updated {
		t.Fatalf("set plan-first state: updated=%v err=%v", updated, err)
	}
	approval := answeredPlanFirstCall(t, fixture, fixture.loose, 1, "")
	messenger := newFakeDecisionMessenger()
	messenger.errs[fixture.loose] = fmt.Errorf("%w: worker stopped", ErrSessionEnded)
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
	if pending, err := deliverer.RunDue(context.Background()); err != nil || pending != 1 {
		t.Fatalf("stopped approval: pending=%d err=%v", pending, err)
	}

	decline, err := fixture.service.Answer(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, approval.ID, AnswerInput{
		Choice: domain.DecisionChoiceOption, Option: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	delete(messenger.errs, fixture.loose)
	if pending, err := deliverer.RunDue(context.Background()); err != nil || pending != 0 {
		t.Fatalf("resumed delivery: pending=%d err=%v", pending, err)
	}
	if len(messenger.messages) != 1 || messenger.messages[0].entryID != decline.StandingEntryID ||
		!strings.Contains(messenger.messages[0].text, "Do not proceed") {
		t.Fatalf("delivered messages = %+v, want only current decline %s", messenger.messages, decline.StandingEntryID)
	}
	record, ok, err := fixture.store.GetSession(context.Background(), fixture.loose)
	if err != nil || !ok || record.PlanFirstState != domain.PlanFirstDeclined {
		t.Fatalf("declined worker state=%q ok=%v err=%v", record.PlanFirstState, ok, err)
	}
	entries, err := fixture.store.ListDecisionEntries(context.Background(), approval.ID)
	if err != nil {
		t.Fatal(err)
	}
	statuses := map[string]string{}
	for _, entry := range entries {
		if entry.Kind != domain.DecisionKindDelivered {
			continue
		}
		var payload domain.DecisionDeliveredPayload
		if json.Unmarshal(entry.Payload, &payload) == nil {
			statuses[payload.ForEntry] = payload.Status
		}
	}
	if statuses[approval.StandingEntryID] != "superseded" || statuses[decline.StandingEntryID] != domain.DecisionDeliveredSent {
		t.Fatalf("delivery statuses = %+v", statuses)
	}
}

func TestDelivererSkipsAnOlderPlanCallWhenAReplacementIsAlreadyAnswered(t *testing.T) {
	fixture := newDecisionService(t)
	if updated, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.loose, domain.PlanFirstPending); err != nil || !updated {
		t.Fatalf("set plan-first state: updated=%v err=%v", updated, err)
	}
	approval := answeredPlanFirstCall(t, fixture, fixture.loose, 1, "")
	decline := answeredPlanFirstCall(t, fixture, fixture.loose, 3, "")
	messenger := newFakeDecisionMessenger()

	pending, err := newTestDeliverer(fixture.store, messenger, "h_a").RunDue(context.Background())
	if err != nil || pending != 0 {
		t.Fatalf("delivery pending=%d err=%v", pending, err)
	}
	if len(messenger.messages) != 1 || messenger.messages[0].entryID != decline.StandingEntryID ||
		!strings.Contains(messenger.messages[0].text, "Do not proceed") {
		t.Fatalf("delivered messages = %+v, want only replacement decline %s", messenger.messages, decline.StandingEntryID)
	}
	entries, err := fixture.store.ListDecisionEntries(context.Background(), approval.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Kind != domain.DecisionKindDelivered {
			continue
		}
		var payload domain.DecisionDeliveredPayload
		if json.Unmarshal(entry.Payload, &payload) == nil && payload.ForEntry == approval.StandingEntryID && payload.Status == domain.DecisionDeliveredSuperseded {
			return
		}
	}
	t.Fatalf("older approval %s was not recorded as superseded: %+v", approval.StandingEntryID, entries)
}

func TestDelivererUsesLedgerOrderWhenAReplacementClockMovesBackward(t *testing.T) {
	fixture := newDecisionService(t)
	if updated, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.loose, domain.PlanFirstPending); err != nil || !updated {
		t.Fatalf("set plan-first state: updated=%v err=%v", updated, err)
	}
	approval := answeredPlanFirstCall(t, fixture, fixture.loose, 1, "")
	*fixture.now = approval.RaisedAt.Add(-time.Hour)
	decline := answeredPlanFirstCall(t, fixture, fixture.loose, 3, "")
	if !decline.RaisedAt.Before(approval.RaisedAt) {
		t.Fatalf("replacement raised at %s, want before %s", decline.RaisedAt, approval.RaisedAt)
	}
	messenger := newFakeDecisionMessenger()

	pending, err := newTestDeliverer(fixture.store, messenger, "h_a").RunDue(context.Background())
	if err != nil || pending != 0 {
		t.Fatalf("delivery pending=%d err=%v", pending, err)
	}
	if len(messenger.messages) != 1 || messenger.messages[0].entryID != decline.StandingEntryID ||
		!strings.Contains(messenger.messages[0].text, "Do not proceed") {
		t.Fatalf("delivered messages = %+v, want only ledger-newest decline %s", messenger.messages, decline.StandingEntryID)
	}
}

func TestRaisingAReplacementPlanCallClosesAnApprovedGate(t *testing.T) {
	fixture := newDecisionService(t)
	if updated, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.loose, domain.PlanFirstPending); err != nil || !updated {
		t.Fatalf("set plan-first state: updated=%v err=%v", updated, err)
	}
	answeredPlanFirstCall(t, fixture, fixture.loose, 1, "")
	if pending, err := newTestDeliverer(fixture.store, newFakeDecisionMessenger(), "h_a").RunDue(context.Background()); err != nil || pending != 0 {
		t.Fatalf("deliver approval: pending=%d err=%v", pending, err)
	}
	raisePlanFirstCall(t, fixture, fixture.loose)
	record, ok, err := fixture.store.GetSession(context.Background(), fixture.loose)
	if err != nil || !ok || record.PlanFirstState != domain.PlanFirstPending {
		t.Fatalf("replacement gate state=%q ok=%v err=%v", record.PlanFirstState, ok, err)
	}
}

func TestRaisingAReplacementPlanCallWithdrawsTheUnansweredCall(t *testing.T) {
	fixture := newDecisionService(t)
	if updated, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.loose, domain.PlanFirstPending); err != nil || !updated {
		t.Fatalf("set plan-first state: updated=%v err=%v", updated, err)
	}
	first := raisePlanFirstCall(t, fixture, fixture.loose)
	second := raisePlanFirstCall(t, fixture, fixture.loose)

	detail, err := fixture.service.Get(context.Background(), first.ID)
	if err != nil || detail.Call.State != domain.DecisionStateWithdrawn {
		t.Fatalf("superseded call state=%q err=%v, want withdrawn", detail.Call.State, err)
	}
	needsYou, err := fixture.service.List(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, ScopeNeedsYou)
	if err != nil || len(needsYou) != 1 || needsYou[0].ID != second.ID {
		t.Fatalf("needs-you calls=%+v err=%v, want only %s", needsYou, err, second.ID)
	}
}

func TestDelivererSerializesPlanApprovalWithChangedAnswer(t *testing.T) {
	fixture := newDecisionService(t)
	if updated, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.loose, domain.PlanFirstPending); err != nil || !updated {
		t.Fatalf("set plan-first state: updated=%v err=%v", updated, err)
	}
	approval := answeredPlanFirstCall(t, fixture, fixture.loose, 1, "")
	messenger := &blockingDecisionMessenger{
		fakeDecisionMessenger: newFakeDecisionMessenger(), block: fixture.loose,
		started: make(chan struct{}, 1), release: make(chan struct{}),
	}
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
	deliverer.mutationGate = fixture.service.mutationGate
	type deliveryResult struct {
		pending int
		err     error
	}
	delivered := make(chan deliveryResult, 1)
	go func() {
		pending, err := deliverer.RunDue(context.Background())
		delivered <- deliveryResult{pending: pending, err: err}
	}()
	<-messenger.started

	type answerResult struct {
		call domain.DecisionCall
		err  error
	}
	answered := make(chan answerResult, 1)
	go func() {
		call, err := fixture.service.Answer(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, approval.ID, AnswerInput{
			Choice: domain.DecisionChoiceOption, Option: 3,
		})
		answered <- answerResult{call: call, err: err}
	}()
	answeredBeforeDelivery := false
	var answer answerResult
	select {
	case answer = <-answered:
		answeredBeforeDelivery = true
	case <-time.After(50 * time.Millisecond):
	}
	close(messenger.release)
	result := <-delivered
	if !answeredBeforeDelivery {
		answer = <-answered
	}
	if result.err != nil || result.pending != 0 || answer.err != nil {
		t.Fatalf("delivery=%+v answer=%+v", result, answer)
	}
	record, ok, err := fixture.store.GetSession(context.Background(), fixture.loose)
	if answeredBeforeDelivery || err != nil || !ok || record.PlanFirstState != domain.PlanFirstDeclined ||
		answer.call.Option != 3 {
		t.Fatalf("answeredBeforeDelivery=%v state=%q ok=%v err=%v answer=%+v", answeredBeforeDelivery, record.PlanFirstState, ok, err, answer.call)
	}
}

func TestDelivererSerializesPlanCallsForTheSameOwner(t *testing.T) {
	fixture := newDecisionService(t)
	if updated, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.loose, domain.PlanFirstPending); err != nil || !updated {
		t.Fatalf("set plan-first state: updated=%v err=%v", updated, err)
	}
	older := answeredPlanFirstCall(t, fixture, fixture.loose, 1, "")
	answeredPlanFirstCall(t, fixture, fixture.loose, 1, "")
	messenger := &blockingDecisionMessenger{
		fakeDecisionMessenger: newFakeDecisionMessenger(), block: fixture.loose,
		started: make(chan struct{}, 1), release: make(chan struct{}),
	}
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
	deliverer.mutationGate = fixture.service.mutationGate
	delivered := make(chan error, 1)
	go func() {
		_, err := deliverer.RunDue(context.Background())
		delivered <- err
	}()
	<-messenger.started

	answered := make(chan error, 1)
	go func() {
		_, err := fixture.service.Answer(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, older.ID, AnswerInput{
			Choice: domain.DecisionChoiceOption, Option: 3,
		})
		answered <- err
	}()
	answerBlocked := false
	var answerErr error
	select {
	case answerErr = <-answered:
	case <-time.After(50 * time.Millisecond):
		answerBlocked = true
	}
	close(messenger.release)
	if answerBlocked {
		answerErr = <-answered
	}
	if deliveryErr := <-delivered; deliveryErr != nil || apiCode(answerErr) != "DECISION_SUPERSEDED" {
		t.Fatalf("deliveryErr=%v answerErr=%v", deliveryErr, answerErr)
	}
	record, ok, err := fixture.store.GetSession(context.Background(), fixture.loose)
	if !answerBlocked || err != nil || !ok || record.PlanFirstState != domain.PlanFirstApproved {
		t.Fatalf("answerBlocked=%v state=%q ok=%v err=%v", answerBlocked, record.PlanFirstState, ok, err)
	}
}

func TestBlockedPlanDeliveryDoesNotBlockUnrelatedDecisionMutation(t *testing.T) {
	fixture := newDecisionService(t)
	if updated, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.loose, domain.PlanFirstPending); err != nil || !updated {
		t.Fatalf("set plan-first state: updated=%v err=%v", updated, err)
	}
	answeredPlanFirstCall(t, fixture, fixture.loose, 1, "")
	unrelated := raiseDecision(t, fixture, fixture.w1)
	messenger := &blockingDecisionMessenger{
		fakeDecisionMessenger: newFakeDecisionMessenger(), block: fixture.loose,
		started: make(chan struct{}, 1), release: make(chan struct{}),
	}
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
	deliverer.mutationGate = fixture.service.mutationGate
	deliverer.attemptTimeout = time.Second
	delivered := make(chan error, 1)
	go func() {
		_, err := deliverer.RunDue(context.Background())
		delivered <- err
	}()
	<-messenger.started

	answered := make(chan error, 1)
	go func() {
		_, err := fixture.service.Answer(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, unrelated.ID, AnswerInput{
			Choice: domain.DecisionChoiceOption, Option: 1,
		})
		answered <- err
	}()
	var answerErr error
	blocked := false
	select {
	case answerErr = <-answered:
	case <-time.After(100 * time.Millisecond):
		blocked = true
	}
	close(messenger.release)
	if blocked {
		answerErr = <-answered
	}
	if deliveryErr := <-delivered; deliveryErr != nil || answerErr != nil || blocked {
		t.Fatalf("unrelated mutation blocked=%v answerErr=%v deliveryErr=%v", blocked, answerErr, deliveryErr)
	}
}

func TestDelivererBoundsBlockedPlanDelivery(t *testing.T) {
	fixture := newDecisionService(t)
	if updated, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.loose, domain.PlanFirstPending); err != nil || !updated {
		t.Fatalf("set plan-first state: updated=%v err=%v", updated, err)
	}
	answeredPlanFirstCall(t, fixture, fixture.loose, 1, "")
	messenger := &blockingDecisionMessenger{
		fakeDecisionMessenger: newFakeDecisionMessenger(), block: fixture.loose,
		started: make(chan struct{}, 1), release: make(chan struct{}),
	}
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
	deliverer.mutationGate = fixture.service.mutationGate
	deliverer.attemptTimeout = 20 * time.Millisecond

	pending, err := deliverer.RunDue(context.Background())
	if err != nil || pending != 1 {
		t.Fatalf("RunDue() pending=%d err=%v, want one retryable delivery", pending, err)
	}
}

func TestDelivererRequiresANoteThenAcceptsTheReplacementPlanCall(t *testing.T) {
	fixture := newDecisionService(t)
	if updated, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.w1, domain.PlanFirstPending); err != nil || !updated {
		t.Fatalf("set plan-first state: updated=%v err=%v", updated, err)
	}
	answeredPlanFirstCall(t, fixture, fixture.w1, 2, "")
	messenger := newFakeDecisionMessenger()
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
	if pending, err := deliverer.RunDue(context.Background()); err != nil || pending != 0 {
		t.Fatalf("deliver missing-note answer: pending=%d err=%v", pending, err)
	}
	record, ok, err := fixture.store.GetSession(context.Background(), fixture.w1)
	if err != nil || !ok || record.PlanFirstState != domain.PlanFirstPending {
		t.Fatalf("missing-note state=%q ok=%v err=%v", record.PlanFirstState, ok, err)
	}

	second := answeredPlanFirstCall(t, fixture, fixture.w1, 2, "Keep the existing API shape.")
	if pending, err := deliverer.RunDue(context.Background()); err != nil || pending != 0 {
		t.Fatalf("deliver noted answer: pending=%d err=%v", pending, err)
	}
	record, ok, err = fixture.store.GetSession(context.Background(), fixture.w1)
	if err != nil || !ok || record.PlanFirstState != domain.PlanFirstApproved {
		t.Fatalf("noted state=%q ok=%v err=%v second=%s", record.PlanFirstState, ok, err, second.ID)
	}
}

func raisePlanFirstCall(t *testing.T, fixture decisionServiceFixture, session domain.SessionID) domain.DecisionCall {
	t.Helper()
	input := validRaiseInput()
	input.Title = "Approve this plan?"
	input.Reference = domain.PlanFirstDecisionReference
	input.Options = []domain.DecisionOption{
		{Label: "Approve", Consequence: "Start implementation exactly as planned.", Recommended: true},
		{Label: "Approve with changes", Consequence: "Apply the approval note, then start implementation."},
		{Label: "Do not proceed", Consequence: "Stop without implementation changes."},
	}
	call, err := fixture.service.Raise(context.Background(), Actor{Session: session}, input)
	if err != nil {
		t.Fatal(err)
	}
	return call
}

func answeredPlanFirstCall(t *testing.T, fixture decisionServiceFixture, session domain.SessionID, option int, note string) domain.DecisionCall {
	t.Helper()
	call := raisePlanFirstCall(t, fixture, session)
	var err error
	call, err = fixture.service.Answer(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, call.ID, AnswerInput{
		Choice: domain.DecisionChoiceOption, Option: option, Note: note,
	})
	if err != nil {
		t.Fatal(err)
	}
	return call
}

func TestFallbackRecipientRecordsOutcomeAfterDelivery(t *testing.T) {
	fixture := newDecisionService(t)
	call := answeredCall(t, fixture, fixture.w1)
	terminateDecisionSession(t, fixture, fixture.w1)
	messenger := &blockingDecisionMessenger{
		fakeDecisionMessenger: newFakeDecisionMessenger(),
		block:                 fixture.orch, started: make(chan struct{}, 1), release: make(chan struct{}),
	}
	deliverer := newTestDelivererWithAuthorizer(fixture.store, messenger, "h_a", fixture.service)
	deliverer.mutationGate = fixture.service.mutationGate
	type deliveryResult struct {
		pending int
		err     error
	}
	done := make(chan deliveryResult, 1)
	go func() {
		pending, err := deliverer.RunDue(context.Background())
		done <- deliveryResult{pending: pending, err: err}
	}()
	<-messenger.started
	type outcomeResult struct {
		completed domain.DecisionCall
		err       error
	}
	outcome := make(chan outcomeResult, 1)
	go func() {
		completed, err := fixture.service.RecordOutcome(context.Background(), Actor{Session: fixture.orch}, call.ID, OutcomeInput{ForEntry: call.StandingEntryID, Text: "Carried it out"})
		outcome <- outcomeResult{completed, err}
	}()
	select {
	case got := <-outcome:
		t.Fatalf("outcome completed during delivery: %v", got.err)
	case <-time.After(100 * time.Millisecond):
	}
	close(messenger.release)
	got := <-outcome
	completed, outcomeErr := got.completed, got.err
	result := <-done
	if outcomeErr != nil {
		t.Fatalf("RecordOutcome while delivery blocked: %v", outcomeErr)
	}
	if completed.State != domain.DecisionStateDone || result.err != nil || result.pending != 0 {
		t.Fatalf("completed=%+v delivery=%+v", completed, result)
	}
}

func TestAcceptedFallbackGrantSurvivesAFailedRetry(t *testing.T) {
	fixture := newDecisionService(t)
	call := answeredCall(t, fixture, fixture.w1)
	terminateDecisionSession(t, fixture, fixture.w1)
	messenger := newFakeDecisionMessenger()
	store := &failingAppendStore{DeliveryStore: fixture.store, fail: true}
	deliverer := newTestDelivererWithAuthorizer(store, messenger, "h_a", fixture.service)

	pending, err := deliverer.RunDue(context.Background())
	if err != nil || pending != 1 || len(messenger.messages) != 1 || messenger.messages[0].session != fixture.orch {
		t.Fatalf("accepted send pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	messenger.errs[fixture.orch] = errors.New("composer busy")
	pending, err = deliverer.RunDue(context.Background())
	if err != nil || pending != 1 {
		t.Fatalf("failed retry pending=%d err=%v", pending, err)
	}

	completed, err := fixture.service.RecordOutcome(context.Background(), Actor{Session: fixture.orch}, call.ID, OutcomeInput{ForEntry: call.StandingEntryID, Text: "Carried it out"})
	if err != nil || completed.State != domain.DecisionStateDone {
		t.Fatalf("RecordOutcome after failed retry = %+v, %v", completed, err)
	}
}

func TestFallbackRecipientKeepsOutcomeAuthorityAfterUnconfirmedDelivery(t *testing.T) {
	fixture := newDecisionService(t)
	call := answeredCall(t, fixture, fixture.w1)
	terminateDecisionSession(t, fixture, fixture.w1)
	messenger := &unconfirmedDecisionMessenger{
		fakeDecisionMessenger: newFakeDecisionMessenger(),
		unconfirmed:           fixture.orch,
	}
	deliverer := newTestDelivererWithAuthorizer(fixture.store, messenger, "h_a", fixture.service)

	pending, err := deliverer.RunDue(context.Background())
	if err != nil || pending != 1 || len(messenger.messages) != 1 || messenger.messages[0].session != fixture.orch {
		t.Fatalf("unconfirmed send pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	completed, err := fixture.service.RecordOutcome(context.Background(), Actor{Session: fixture.orch}, call.ID, OutcomeInput{
		ForEntry: call.StandingEntryID,
		Text:     "Carried it out",
	})
	if err != nil || completed.State != domain.DecisionStateDone {
		t.Fatalf("RecordOutcome after unconfirmed delivery = %+v, %v", completed, err)
	}
}

func TestClosedUnconfirmedAnswerDoesNotRetry(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart=%t", restart), func(t *testing.T) {
			ctx := context.Background()
			fixture := newDecisionService(t)
			call := answeredCall(t, fixture, fixture.w1)
			terminateDecisionSession(t, fixture, fixture.w1)
			messenger := &unconfirmedDecisionMessenger{fakeDecisionMessenger: newFakeDecisionMessenger(), unconfirmed: fixture.orch}
			deliverer := newTestDelivererWithAuthorizer(fixture.store, messenger, "h_a", fixture.service)
			if pending, err := deliverer.RunDue(ctx); err != nil || pending != 1 || len(messenger.messages) != 1 {
				t.Fatalf("unconfirmed: pending=%d messages=%d err=%v", pending, len(messenger.messages), err)
			}
			if _, err := fixture.service.RecordOutcome(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, OutcomeInput{ForEntry: call.StandingEntryID, Text: "Done by hand"}); err != nil {
				t.Fatal(err)
			}
			before, err := fixture.store.ListDecisionEntries(ctx, call.ID)
			if err != nil {
				t.Fatal(err)
			}
			if restart {
				deliverer = newTestDelivererWithAuthorizer(fixture.store, messenger, "h_a", fixture.service)
			}
			pending, err := deliverer.RunDue(ctx)
			after, listErr := fixture.store.ListDecisionEntries(ctx, call.ID)
			if err != nil || listErr != nil || pending != 0 || len(messenger.messages) != 1 || len(after) != len(before) || !fixture.service.fallbackOutcomeAllowed(call.ID, call.StandingEntryID, fixture.orch) {
				t.Fatalf("closed: pending=%d messages=%d entries=%d/%d grant=%t err=%v listErr=%v", pending, len(messenger.messages), len(before), len(after), fixture.service.fallbackOutcomeAllowed(call.ID, call.StandingEntryID, fixture.orch), err, listErr)
			}
		})
	}
}

func TestDelivererLeavesOtherMachinesCallsAlone(t *testing.T) {
	fixture := newDecisionService(t)
	answeredCall(t, fixture, fixture.w1)
	messenger := newFakeDecisionMessenger()
	pending, err := newTestDeliverer(fixture.store, messenger, "h_b").RunDue(context.Background())
	if err != nil || pending != 0 || len(messenger.messages) != 0 {
		t.Fatalf("RunDue() pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
}

func newFakeDecisionMessenger() *fakeDecisionMessenger {
	return &fakeDecisionMessenger{errs: make(map[domain.SessionID]error)}
}

func newTestDeliverer(store DeliveryStore, messenger Messenger, hostID string) *Deliverer {
	return newTestDelivererWithAuthorizer(store, messenger, hostID, nil)
}

func newTestDelivererWithAuthorizer(store DeliveryStore, messenger Messenger, hostID string, authorizer FallbackOutcomeAuthorizer) *Deliverer {
	nextID := 0
	return NewDeliverer(DelivererDeps{
		Store: store, Messenger: messenger, HostID: hostID,
		FallbackAuthorizer: authorizer,
		Now:                func() time.Time { return time.UnixMilli(5_000_000).UTC() },
		NewID: func(prefix string) string {
			nextID++
			return fmt.Sprintf("%stest-%d", prefix, nextID)
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
}

func answeredCall(t *testing.T, fixture decisionServiceFixture, session domain.SessionID) domain.DecisionCall {
	t.Helper()
	call := raiseDecision(t, fixture, session)
	answered, err := fixture.service.Answer(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, call.ID, AnswerInput{
		Choice: domain.DecisionChoiceOption, Option: 1, Note: "Rotate monthly.",
	})
	if err != nil {
		t.Fatal(err)
	}
	return answered
}

func terminateDecisionSession(t *testing.T, fixture decisionServiceFixture, id domain.SessionID) {
	t.Helper()
	record, ok, err := fixture.store.GetSession(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("GetSession(%s) = %+v, %v, %v", id, record, ok, err)
	}
	record.IsTerminated = true
	if err := fixture.store.UpdateSession(context.Background(), record); err != nil {
		t.Fatalf("terminate %s: %v", id, err)
	}
}

func setDecisionSessionActivity(t *testing.T, fixture decisionServiceFixture, id domain.SessionID, state domain.ActivityState) {
	t.Helper()
	record, ok, err := fixture.store.GetSession(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("GetSession(%s) = %+v, %v, %v", id, record, ok, err)
	}
	record.Activity.State = state
	if err := fixture.store.UpdateSession(context.Background(), record); err != nil {
		t.Fatalf("set %s %s: %v", id, state, err)
	}
}

func getDecisionCall(t *testing.T, fixture decisionServiceFixture, id string) domain.DecisionCall {
	t.Helper()
	call, ok, err := fixture.store.GetDecisionCall(context.Background(), id)
	if err != nil || !ok {
		t.Fatalf("GetDecisionCall(%s) = %+v, %v, %v", id, call, ok, err)
	}
	return call
}

func overruledDecision(t *testing.T, fixture decisionServiceFixture, owner domain.SessionID) domain.DecisionCall {
	t.Helper()
	setShopAutonomy(t, fixture, domain.AutonomyConfig{Mode: domain.AutonomyOn})
	call, err := fixture.service.Decide(context.Background(), Actor{Session: owner}, validDecideInput())
	if err != nil {
		t.Fatal(err)
	}
	overruled, err := fixture.service.Overrule(context.Background(), Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, "Keep both open.")
	if err != nil {
		t.Fatal(err)
	}
	return overruled
}

func TestDelivererSendsAnOverruleToTheOwningSession(t *testing.T) {
	fixture := newDecisionService(t)
	overruled := overruledDecision(t, fixture, fixture.w1)
	messenger := newFakeDecisionMessenger()
	pending, err := newTestDeliverer(fixture.store, messenger, "h_a").RunDue(context.Background())
	if err != nil || pending != 0 || len(messenger.messages) != 1 {
		t.Fatalf("pending=%d messages=%+v err=%v", pending, messenger.messages, err)
	}
	sent := messenger.messages[0]
	if sent.session != fixture.w1 || sent.text != DeliveryMessage(overruled, NoHandover) || !strings.HasPrefix(sent.text, "I overruled the decision you made for me") {
		t.Fatalf("sent = %+v", sent)
	}
	stored := getDecisionCall(t, fixture, overruled.ID)
	if stored.Delivery != domain.DecisionDeliverySent || stored.DeliveredTo != fixture.w1 {
		t.Fatalf("stored = %+v", stored)
	}
}

func TestDelivererFallsBackForAnOverruleWhenTheOwnerEnded(t *testing.T) {
	fixture := newDecisionService(t)
	overruledDecision(t, fixture, fixture.w1)
	terminateDecisionSession(t, fixture, fixture.w1)
	messenger := newFakeDecisionMessenger()
	if _, err := newTestDeliverer(fixture.store, messenger, "h_a").RunDue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(messenger.messages) != 1 || messenger.messages[0].session != fixture.orch ||
		!strings.HasPrefix(messenger.messages[0].text, "I overruled a decision made for me by") {
		t.Fatalf("messages = %+v", messenger.messages)
	}
}

func TestResultDeliveryFreshness(t *testing.T) {
	for _, tc := range []struct {
		name, seen, current                     string
		captureErr                              error
		wantDelivery                            domain.DecisionDeliveryState
		wantPending, wantMessages, wantCaptures int
	}{
		{"matching", "v1", "v1", nil, domain.DecisionDeliverySent, 0, 1, 1},
		{"different seen", "v2", "v1", nil, domain.DecisionDeliveryState("outdated"), 0, 0, 1},
		{"changed", "v1", "v2", nil, domain.DecisionDeliveryState("outdated"), 0, 0, 1},
		{"unseen", "", "", errors.New("unreadable"), domain.DecisionDeliveryState("outdated"), 0, 0, 0},
		{"dirty", "v1", "", workspacesnapshot.ErrDirty, domain.DecisionDeliveryState("outdated"), 0, 0, 1},
		{"unreadable", "v1", "", errors.New("unreadable"), domain.DecisionDeliveryPending, 1, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			f := newDecisionService(t)
			f.service.store = &resultTestStore{Store: f.store, report: domain.ReportRecord{ID: "rpt_test", SessionID: f.w1, State: domain.ReportDone}, latest: domain.SessionDoneReport{ID: "rpt_test"}}
			f.service.workspaceSnapshot = func(context.Context, string, []domain.SessionWorktreeRecord) (string, error) { return "v1", nil }
			input := validRaiseInput()
			input.ResultReportID = "rpt_test"
			input.Options = nil
			call, err := f.service.Raise(ctx, Actor{Session: f.epic}, input)
			if err != nil {
				t.Fatal(err)
			}
			call, err = f.service.append(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, domain.DecisionKindAnswered, domain.DecisionAnsweredPayload{Choice: domain.DecisionChoiceOption, Option: 1, SeenResultRevision: tc.seen})
			if err != nil {
				t.Fatal(err)
			}
			m := newFakeDecisionMessenger()
			d := newTestDeliverer(f.store, m, "h_a")
			captures := 0
			d.workspaceSnapshot = func(context.Context, string, []domain.SessionWorktreeRecord) (string, error) {
				captures++
				return tc.current, tc.captureErr
			}
			pending, err := d.RunDue(ctx)
			got := getDecisionCall(t, f, call.ID)
			if err != nil || pending != tc.wantPending || got.Delivery != tc.wantDelivery || len(m.messages) != tc.wantMessages || len(m.attempts) != tc.wantMessages || captures != tc.wantCaptures {
				t.Fatalf("pending=%d delivery=%s messages=%d attempts=%d captures=%d err=%v", pending, got.Delivery, len(m.messages), len(m.attempts), captures, err)
			}
			if got.Delivery == domain.DecisionDeliveryState("outdated") {
				pending, err = d.RunDue(ctx)
				if err != nil || pending != 0 || len(m.attempts) != 0 {
					t.Fatalf("retry pending=%d attempts=%d err=%v", pending, len(m.attempts), err)
				}
			}
		})
	}
}

type olderResultDeliveryStore struct{ DeliveryStore }

func (s olderResultDeliveryStore) GetDecisionCall(ctx context.Context, id string) (domain.DecisionCall, bool, error) {
	call, found, err := s.DeliveryStore.GetDecisionCall(ctx, id)
	call.Raised.Result = nil
	return call, found, err
}

func (s olderResultDeliveryStore) ListDecisionCallsAwaitingDelivery(ctx context.Context, origin string) ([]domain.DecisionCall, error) {
	calls, err := s.DeliveryStore.ListDecisionCallsAwaitingDelivery(ctx, origin)
	for i := range calls {
		calls[i].Raised.Result = nil
	}
	return calls, err
}

func TestCopiedOlderInstallationDeliversResultAfterIdentityConflict(t *testing.T) {
	ctx := context.Background()
	newer, older := newDecisionService(t), newDecisionService(t)
	if newer.epic != older.epic {
		t.Fatal("copied installations must have the same session IDs")
	}
	newer.service.store = &resultTestStore{Store: newer.store, report: domain.ReportRecord{ID: "rpt_test", SessionID: newer.w1, State: domain.ReportDone}, latest: domain.SessionDoneReport{ID: "rpt_test"}}
	newer.service.workspaceSnapshot = func(context.Context, string, []domain.SessionWorktreeRecord) (string, error) { return "v1", nil }
	input := validRaiseInput()
	input.ResultReportID, input.Options = "rpt_test", nil
	call, err := newer.service.Raise(ctx, Actor{Session: newer.epic}, input)
	if err != nil {
		t.Fatal(err)
	}
	peer := sqlitetest.MustOpen(t)
	for _, store := range []interface {
		ApplyDecisionEntries(context.Context, string, []domain.DecisionEntry, time.Time) (domain.DecisionApplyResult, error)
	}{older.store, peer} {
		if result, err := store.ApplyDecisionEntries(ctx, "h_a", *newer.appended, *newer.now); err != nil || result.Applied != 1 {
			t.Fatalf("copy raised call: %+v, %v", result, err)
		}
	}
	for _, fork := range []struct {
		store DeliveryStore
		id    string
	}{{newer.store, "dent_new_fork"}, {older.store, "dent_old_fork"}} {
		_, _, err := fork.store.AppendDecisionEntry(ctx, domain.DecisionEntry{ID: fork.id, Origin: "h_a", CallID: call.ID, Kind: "future", Payload: []byte(`{}`), AuthorKind: domain.DecisionAuthorSystem, WrittenAt: *newer.now}, *newer.now)
		if err != nil {
			t.Fatal(err)
		}
	}
	newEntries, err := newer.store.ListDecisionEntries(ctx, call.ID)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := peer.ApplyDecisionEntries(ctx, "h_a", newEntries, *newer.now); err != nil || result.Applied != 1 {
		t.Fatalf("peer receives new fork: %+v, %v", result, err)
	}
	raw, err := json.Marshal(domain.DecisionAnsweredPayload{Choice: domain.DecisionChoiceOption, Option: 1, SeenResultRevision: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	answer, _, err := peer.AppendDecisionEntry(ctx, domain.DecisionEntry{ID: "dent_answer", Origin: "h_b", CallID: call.ID, Kind: domain.DecisionKindAnswered, Payload: raw, AuthorKind: domain.DecisionAuthorPerson, WrittenAt: newer.now.Add(time.Second)}, newer.now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	server := decisionsync.NewServer(decisionsync.ServerDeps{Ledger: peer, HostID: "h_b"})
	engine := decisionsync.NewEngine(decisionsync.EngineDeps{Ledger: older.store, HostID: "h_a"})
	if _, err := engine.Sync(ctx, "h_b", &ledgertest.DirectRemote{Server: server, CallerID: "h_a"}); err != nil {
		t.Fatal(err)
	}
	conflicts, err := older.store.ListDecisionSyncConflicts(ctx)
	if err != nil || len(conflicts) != 1 || conflicts[0].Origin != "h_a" {
		t.Fatalf("older installation conflicts = %+v, %v", conflicts, err)
	}
	m := newFakeDecisionMessenger()
	d := newTestDeliverer(olderResultDeliveryStore{older.store}, m, "h_a")
	d.workspaceSnapshot = func(context.Context, string, []domain.SessionWorktreeRecord) (string, error) {
		t.Fatal("older app should not check the result version")
		return "", nil
	}
	if pending, err := d.RunDue(ctx); err != nil || pending != 0 || len(m.messages) != 1 || m.messages[0].entryID != answer.ID || m.messages[0].session != older.epic {
		t.Fatalf("older delivery: pending=%d messages=%+v err=%v", pending, m.messages, err)
	}
	if result, err := newer.store.ApplyDecisionEntries(ctx, "h_b", []domain.DecisionEntry{answer}, newer.now.Add(time.Second)); err != nil || result.Applied != 1 {
		t.Fatalf("newer receives answer: %+v, %v", result, err)
	}
	checked := newFakeDecisionMessenger()
	newDeliverer := newTestDeliverer(newer.store, checked, "h_a")
	newDeliverer.workspaceSnapshot = func(context.Context, string, []domain.SessionWorktreeRecord) (string, error) { return "v2", nil }
	if pending, err := newDeliverer.RunDue(ctx); err != nil || pending != 0 || len(checked.messages) != 0 {
		t.Fatalf("newer delivery: pending=%d messages=%+v err=%v", pending, checked.messages, err)
	}
	if got := getDecisionCall(t, newer, call.ID); got.Delivery != domain.DecisionDeliveryState("outdated") {
		t.Fatalf("newer delivery state = %s, want outdated", got.Delivery)
	}
}

func TestRequestChangesAfterOutdatedAcceptance(t *testing.T) {
	ctx := context.Background()
	f := newDecisionService(t)
	f.service.store = &resultTestStore{Store: f.store, report: domain.ReportRecord{ID: "rpt_test", SessionID: f.w1, State: domain.ReportDone}, latest: domain.SessionDoneReport{ID: "rpt_test"}}
	f.service.workspaceSnapshot = func(context.Context, string, []domain.SessionWorktreeRecord) (string, error) { return "v1", nil }
	input := validRaiseInput()
	input.ResultReportID = "rpt_test"
	input.Options = nil
	call, err := f.service.Raise(ctx, Actor{Session: f.epic}, input)
	if err != nil {
		t.Fatal(err)
	}
	call, err = f.service.Answer(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, AnswerInput{Choice: domain.DecisionChoiceOption, Option: 1})
	if err != nil {
		t.Fatal(err)
	}
	m := newFakeDecisionMessenger()
	d := newTestDeliverer(f.store, m, "h_a")
	if pending, err := d.RunDue(ctx); err != nil || pending != 0 {
		t.Fatalf("outdate pending=%d err=%v", pending, err)
	}
	call, err = f.service.Answer(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, AnswerInput{Choice: domain.DecisionChoiceOption, Option: 2, Note: "Please revise the result."})
	if err != nil {
		t.Fatal(err)
	}
	if pending, err := d.RunDue(ctx); err != nil || pending != 0 || len(m.messages) != 1 || m.messages[0].entryID != call.StandingEntryID {
		t.Fatalf("changes pending=%d messages=%+v err=%v", pending, m.messages, err)
	}
}

func TestRetirementAndSyncedOutcomeWaitForDelivery(t *testing.T) {
	for _, mutation := range []string{"retire", "sync"} {
		t.Run(mutation, func(t *testing.T) {
			ctx := context.Background()
			fixture := newDecisionService(t)
			call := answeredCall(t, fixture, fixture.w1)
			person := Actor{Surface: domain.RequestSurfaceDesktop}
			if _, err := fixture.service.RecordOutcome(ctx, person, call.ID, OutcomeInput{ForEntry: call.StandingEntryID, Text: "Done"}); err != nil {
				t.Fatal(err)
			}
			call, err := fixture.service.write(ctx, domain.DecisionEntry{CallID: call.ID, Kind: domain.DecisionKindAnswered, AuthorKind: domain.DecisionAuthorPerson}, domain.DecisionAnsweredPayload{Choice: domain.DecisionChoiceOption, Option: 2})
			if err != nil {
				t.Fatal(err)
			}
			messenger := &blockingDecisionMessenger{fakeDecisionMessenger: newFakeDecisionMessenger(), block: fixture.w1, started: make(chan struct{}, 1), release: make(chan struct{})}
			deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
			deliverer.mutationGate = fixture.service.mutationGate
			delivered := make(chan error, 1)
			go func() { _, err := deliverer.RunDue(ctx); delivered <- err }()
			<-messenger.started
			changed := make(chan error, 1)
			go func() {
				if mutation == "retire" {
					_, err := fixture.service.Retire(ctx, person, call.ID, true)
					changed <- err
					return
				}
				payload, _ := json.Marshal(domain.DecisionOutcomePayload{ForEntry: call.StandingEntryID, Text: "Done remotely"})
				entry := domain.DecisionEntry{ID: "dent_remote_outcome", Origin: "h_b", OriginSeq: 1, Stamp: domain.DecisionStamp{WallMS: 9000000}, CallID: call.ID, Kind: domain.DecisionKindOutcome, Payload: payload, WrittenAt: time.UnixMilli(9000000).UTC(), AuthorKind: domain.DecisionAuthorPerson, AuthorSurface: domain.RequestSurfaceDesktop}
				_, err := fixture.service.ApplySyncedEntries(ctx, "h_b", []domain.DecisionEntry{entry}, time.UnixMilli(9000000))
				changed <- err
			}()
			select {
			case err := <-changed:
				t.Fatalf("%s completed during send: %v", mutation, err)
			case <-time.After(100 * time.Millisecond):
			}
			close(messenger.release)
			if err := <-delivered; err != nil {
				t.Fatal(err)
			}
			if err := <-changed; err != nil {
				t.Fatal(err)
			}
			entries, err := fixture.store.ListDecisionEntries(ctx, call.ID)
			if err != nil {
				t.Fatal(err)
			}
			current, closed, ok := domain.ReduceDecisionCallForDelivery(entries)
			if !ok || (mutation == "retire" && !current.Retired) || (mutation == "sync" && !closed) {
				t.Fatalf("mutation lost: %+v closed=%v", current, closed)
			}
			if pending, err := deliverer.RunDue(ctx); err != nil || pending != 0 || len(messenger.messages) != 1 {
				t.Fatalf("after mutation pending=%d messages=%d err=%v", pending, len(messenger.messages), err)
			}
		})
	}
}

func TestOutcomeWaitEndsWhenDeliveryIsUnconfirmed(t *testing.T) {
	ctx := context.Background()
	fixture := newDecisionService(t)
	call := answeredCall(t, fixture, fixture.w1)
	terminateDecisionSession(t, fixture, fixture.w1)
	messenger := &blockingDecisionMessenger{fakeDecisionMessenger: newFakeDecisionMessenger(), block: fixture.orch, started: make(chan struct{}, 1), release: make(chan struct{}), timeoutUnconfirmed: true}
	deliverer := newTestDelivererWithAuthorizer(fixture.store, messenger, "h_a", fixture.service)
	deliverer.mutationGate = fixture.service.mutationGate
	delivered := make(chan error, 1)
	go func() { _, err := deliverer.RunDue(ctx); delivered <- err }()
	<-messenger.started
	outcome := make(chan error, 1)
	go func() {
		_, err := fixture.service.RecordOutcome(ctx, Actor{Session: fixture.orch}, call.ID, OutcomeInput{ForEntry: call.StandingEntryID, Text: "Done"})
		outcome <- err
	}()
	select {
	case err := <-outcome:
		t.Fatalf("outcome completed during delivery: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(messenger.release)
	if err := <-delivered; err != nil {
		t.Fatal(err)
	}
	if err := <-outcome; err != nil {
		t.Fatal(err)
	}
	if pending, err := deliverer.RunDue(ctx); err != nil || pending != 0 || len(messenger.messages) != 0 {
		t.Fatalf("after unconfirmed delivery pending=%d messages=%d err=%v", pending, len(messenger.messages), err)
	}
}

type blockedFallbackLookupStore struct {
	DeliveryStore
	started chan struct{}
	release chan struct{}
}

func (s *blockedFallbackLookupStore) ListSessions(ctx context.Context, _ domain.ProjectID) ([]domain.SessionRecord, error) {
	close(s.started)
	select {
	case <-s.release:
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestClosedAnswerDoesNotRecordNoRecipientAfterLookup(t *testing.T) {
	ctx := context.Background()
	fixture := newDecisionService(t)
	call := answeredCall(t, fixture, fixture.w1)
	terminateDecisionSession(t, fixture, fixture.w1)
	store := &blockedFallbackLookupStore{DeliveryStore: fixture.store, started: make(chan struct{}), release: make(chan struct{})}
	messenger := newFakeDecisionMessenger()
	deliverer := newTestDeliverer(store, messenger, "h_a")
	deliverer.mutationGate = fixture.service.mutationGate
	type result struct {
		pending int
		err     error
	}
	done := make(chan result, 1)
	go func() { pending, err := deliverer.RunDue(ctx); done <- result{pending, err} }()
	<-store.started
	if _, err := fixture.service.RecordOutcome(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, OutcomeInput{ForEntry: call.StandingEntryID, Text: "Done"}); err != nil {
		t.Fatal(err)
	}
	before, err := fixture.store.ListDecisionEntries(ctx, call.ID)
	if err != nil {
		t.Fatal(err)
	}
	close(store.release)
	got := <-done
	after, err := fixture.store.ListDecisionEntries(ctx, call.ID)
	if err != nil || got.err != nil || got.pending != 0 || len(after) != len(before) || len(messenger.messages) != 0 {
		t.Fatalf("result=%+v entries=%d/%d messages=%d err=%v", got, len(before), len(after), len(messenger.messages), err)
	}
}
