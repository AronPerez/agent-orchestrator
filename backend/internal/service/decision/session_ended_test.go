package decision

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func endSessionForTest(t *testing.T, fixture decisionServiceFixture, id domain.SessionID) {
	t.Helper()
	ctx := context.Background()
	record, found, err := fixture.store.GetSession(ctx, id)
	if err != nil || !found {
		t.Fatalf("get session %s: found=%v err=%v", id, found, err)
	}
	record.IsTerminated = true
	if err := fixture.store.UpdateSession(ctx, record); err != nil {
		t.Fatal(err)
	}
}

// deliveredAnswer raises a call from owner and answers it. With deliveredTo set,
// the answer is also recorded as delivered to that session.
func deliveredAnswer(t *testing.T, fixture decisionServiceFixture, owner, deliveredTo domain.SessionID) domain.DecisionCall {
	t.Helper()
	ctx := context.Background()
	call, err := fixture.service.Raise(ctx, Actor{Session: owner}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	call, err = fixture.service.Answer(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, AnswerInput{Choice: string(domain.DecisionChoiceOption), Option: 1})
	if err != nil {
		t.Fatal(err)
	}
	if deliveredTo == "" {
		return call
	}
	call, err = fixture.service.write(ctx, domain.DecisionEntry{
		CallID: call.ID, Kind: domain.DecisionKindDelivered, AuthorKind: domain.DecisionAuthorSystem,
	}, domain.DecisionDeliveredPayload{ForEntry: call.StandingEntryID, Status: domain.DecisionDeliveredSent, SessionID: deliveredTo, SessionName: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if call.State != domain.DecisionStateInProgress || call.DeliveredTo != deliveredTo {
		t.Fatalf("answered call = %+v", call)
	}
	return call
}

func storedCall(t *testing.T, fixture decisionServiceFixture, id string) domain.DecisionCall {
	t.Helper()
	call, found, err := fixture.store.GetDecisionCall(context.Background(), id)
	if err != nil || !found {
		t.Fatalf("get call %s: found=%v err=%v", id, found, err)
	}
	return call
}

func TestCloseEndedSessionsClosesOnlyCallsWhoseSessionEnded(t *testing.T) {
	fixture := newDecisionService(t)
	ctx := context.Background()
	ended := deliveredAnswer(t, fixture, fixture.w1, fixture.w1)
	idle := deliveredAnswer(t, fixture, fixture.w2, fixture.w2)
	undelivered := deliveredAnswer(t, fixture, fixture.w1, "")
	waiting, err := fixture.service.Raise(ctx, Actor{Session: fixture.w1}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	endSessionForTest(t, fixture, fixture.w1)
	before := len(*fixture.appended)

	closed, err := fixture.service.CloseEndedSessions(ctx)
	if err != nil || closed != 1 {
		t.Fatalf("closed=%d err=%v; want 1", closed, err)
	}
	got := storedCall(t, fixture, ended.ID)
	if got.State != domain.DecisionStateDone || !got.ClosedBySessionEnd() ||
		got.Outcome != domain.DecisionSessionEndedOutcome || got.OutcomeReason != domain.DecisionOutcomeSessionEnded {
		t.Fatalf("ended call = state %s outcome %q reason %q", got.State, got.Outcome, got.OutcomeReason)
	}
	written := (*fixture.appended)[before:]
	if len(written) != 1 || written[0].Kind != domain.DecisionKindOutcome || written[0].AuthorKind != domain.DecisionAuthorSystem || written[0].AuthorSession != "" {
		t.Fatalf("written = %+v", written)
	}
	var payload domain.DecisionOutcomePayload
	if err := json.Unmarshal(written[0].Payload, &payload); err != nil || payload.ForEntry != ended.StandingEntryID || payload.Reason != domain.DecisionOutcomeSessionEnded {
		t.Fatalf("payload = %+v, err=%v", payload, err)
	}
	// An idle session has not ended; an answer not yet delivered and a call still waiting have no session to wait on.
	for _, open := range []domain.DecisionCall{idle, undelivered, waiting} {
		if got := storedCall(t, fixture, open.ID); got.State != open.State || got.Outcome != "" {
			t.Errorf("call %s = %s %q; want it left %s", open.ID, got.State, got.Outcome, open.State)
		}
	}

	again, err := fixture.service.CloseEndedSessions(ctx)
	if err != nil || again != 0 || len(*fixture.appended) != before+1 {
		t.Fatalf("second pass closed=%d err=%v appended=%d", again, err, len(*fixture.appended)-before)
	}
}

func TestCloseEndedSessionsLeavesAnotherMachinesCalls(t *testing.T) {
	fixture := newDecisionService(t)
	ctx := context.Background()
	remote := remoteRaised(t, fixture)
	answered, err := fixture.service.Answer(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, remote.ID, AnswerInput{Choice: string(domain.DecisionChoiceOption), Option: 1})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(domain.DecisionDeliveredPayload{ForEntry: answered.StandingEntryID, Status: domain.DecisionDeliveredSent, SessionID: fixture.w1, SessionName: "w-1"})
	if err != nil {
		t.Fatal(err)
	}
	vector, err := fixture.store.DecisionVector(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.ApplySyncedEntries(ctx, "h_b", []domain.DecisionEntry{{
		ID: "dent_remote_delivered", Origin: "h_b", OriginSeq: vector["h_b"] + 1, Stamp: domain.DecisionStamp{WallMS: 5_000_000},
		CallID: remote.ID, Kind: domain.DecisionKindDelivered, Payload: raw, WrittenAt: time.UnixMilli(5_000_000).UTC(),
		AuthorKind: domain.DecisionAuthorSystem,
	}}, time.UnixMilli(5_000_000)); err != nil {
		t.Fatal(err)
	}
	if got := storedCall(t, fixture, remote.ID); got.State != domain.DecisionStateInProgress || got.DeliveredTo != fixture.w1 {
		t.Fatalf("remote call = %s delivered to %q", got.State, got.DeliveredTo)
	}
	// The remote session shares an id with one that ended here; only its own machine may close it.
	endSessionForTest(t, fixture, fixture.w1)

	closed, err := fixture.service.CloseEndedSessions(ctx)
	if err != nil || closed != 0 {
		t.Fatalf("closed=%d err=%v; want 0", closed, err)
	}
	if got := storedCall(t, fixture, remote.ID); got.State != domain.DecisionStateInProgress {
		t.Fatalf("remote call = %s; want it left In progress", got.State)
	}
}

func TestARestoredSessionReplacesTheSessionEndedClose(t *testing.T) {
	fixture := newDecisionService(t)
	ctx := context.Background()
	call := deliveredAnswer(t, fixture, fixture.w1, fixture.w1)
	endSessionForTest(t, fixture, fixture.w1)
	if closed, err := fixture.service.CloseEndedSessions(ctx); err != nil || closed != 1 {
		t.Fatalf("closed=%d err=%v", closed, err)
	}

	replaced, err := fixture.service.RecordOutcome(ctx, Actor{Session: fixture.w1}, call.ID, OutcomeInput{ForEntry: call.StandingEntryID, Text: "Shipped in PR 9"})
	if err != nil {
		t.Fatal(err)
	}
	if replaced.State != domain.DecisionStateDone || replaced.Outcome != "Shipped in PR 9" || replaced.OutcomeReason != "" || replaced.ClosedBySessionEnd() {
		t.Fatalf("after the real outcome = state %s outcome %q reason %q", replaced.State, replaced.Outcome, replaced.OutcomeReason)
	}
	history, err := fixture.store.ListDecisionEntries(ctx, call.ID)
	if err != nil {
		t.Fatal(err)
	}
	outcomes := 0
	for _, entry := range history {
		if entry.Kind == domain.DecisionKindOutcome {
			outcomes++
		}
	}
	if outcomes != 2 {
		t.Fatalf("history has %d outcomes; want the close and the real one", outcomes)
	}
	// Once a real outcome stands, the call takes no other.
	if _, err := fixture.service.RecordOutcome(ctx, Actor{Session: fixture.w1}, call.ID, OutcomeInput{ForEntry: call.StandingEntryID, Text: "Again"}); apiCode(err) != "DECISION_WRONG_STATE" {
		t.Fatalf("second outcome err=%v; want DECISION_WRONG_STATE", err)
	}
}

func TestEndedSessionSweeperRunsAtStartAndWhenWoken(t *testing.T) {
	fixture := newDecisionService(t)
	ctx, cancel := context.WithCancel(context.Background())
	first := deliveredAnswer(t, fixture, fixture.w1, fixture.w1)
	second := deliveredAnswer(t, fixture, fixture.w2, fixture.w2)
	endSessionForTest(t, fixture, fixture.w1)

	sweeper := NewEndedSessionSweeper(fixture.service, nil)
	done := sweeper.Start(ctx)
	waitForState(t, fixture, first.ID, domain.DecisionStateDone)
	if got := storedCall(t, fixture, second.ID); got.State != domain.DecisionStateInProgress {
		t.Fatalf("second = %s before its session ended", got.State)
	}
	endSessionForTest(t, fixture, fixture.w2)
	sweeper.Wake()
	waitForState(t, fixture, second.ID, domain.DecisionStateDone)

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("sweeper did not stop")
	}
}

func waitForState(t *testing.T, fixture decisionServiceFixture, id string, want domain.DecisionCallState) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := storedCall(t, fixture, id); got.State == want {
			return
		} else if time.Now().After(deadline) {
			t.Fatalf("call %s = %s; want %s", id, got.State, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCloseEndedSessionsTreatsADeletedSessionAsEnded(t *testing.T) {
	fixture := newDecisionService(t)
	ctx := context.Background()
	call := deliveredAnswer(t, fixture, fixture.w1, fixture.w1)
	endSessionForTest(t, fixture, fixture.w1)
	// Only a terminated session can be deleted; one deleted before this version started leaves no record.
	if deleted, err := fixture.store.DeleteTerminatedSession(ctx, fixture.w1); err != nil || !deleted {
		t.Fatalf("delete session: deleted=%v err=%v", deleted, err)
	}
	if closed, err := fixture.service.CloseEndedSessions(ctx); err != nil || closed != 1 {
		t.Fatalf("closed=%d err=%v; want 1", closed, err)
	}
	if got := storedCall(t, fixture, call.ID); !got.ClosedBySessionEnd() {
		t.Fatalf("call = %s %q", got.State, got.OutcomeReason)
	}
}

// staleProjectionStore reads Done calls as a daemon from before the
// session-ended marker stored them: without the reason.
type staleProjectionStore struct {
	Store
	reprojected []string
}

func (s *staleProjectionStore) ListDecisionCallsByState(ctx context.Context, state domain.DecisionCallState, limit int) ([]domain.DecisionCall, error) {
	calls, err := s.Store.ListDecisionCallsByState(ctx, state, limit)
	for i := range calls {
		calls[i].OutcomeReason = ""
	}
	return calls, err
}

func (s *staleProjectionStore) ReprojectDecisionCall(ctx context.Context, id string) (domain.DecisionCall, bool, error) {
	s.reprojected = append(s.reprojected, id)
	return s.Store.ReprojectDecisionCall(ctx, id)
}

func TestBackfillReprojectsOnlyClosesStoredWithoutTheirReason(t *testing.T) {
	fixture := newDecisionService(t)
	ctx := context.Background()
	closed := deliveredAnswer(t, fixture, fixture.w1, fixture.w1)
	sameWords := deliveredAnswer(t, fixture, fixture.w2, fixture.w2)
	plain := deliveredAnswer(t, fixture, fixture.w2, fixture.w2)
	endSessionForTest(t, fixture, fixture.w1)
	if n, err := fixture.service.CloseEndedSessions(ctx); err != nil || n != 1 {
		t.Fatalf("closed=%d err=%v", n, err)
	}
	// A real outcome that happens to use the same words, and an ordinary one.
	for _, c := range []struct {
		call domain.DecisionCall
		text string
	}{{sameWords, domain.DecisionSessionEndedOutcome}, {plain, "Shipped in PR 9"}} {
		if _, err := fixture.service.RecordOutcome(ctx, Actor{Session: fixture.w2}, c.call.ID, OutcomeInput{ForEntry: c.call.StandingEntryID, Text: c.text}); err != nil {
			t.Fatal(err)
		}
	}

	stale := &staleProjectionStore{Store: fixture.store}
	service := New(Deps{Store: stale, HostID: "h_a"})
	changed, err := service.BackfillSessionEndedCloses(ctx)
	if err != nil || changed != 1 || len(stale.reprojected) != 1 || stale.reprojected[0] != closed.ID {
		t.Fatalf("changed=%d reprojected=%v err=%v; want only %s", changed, stale.reprojected, err, closed.ID)
	}
	if got := storedCall(t, fixture, closed.ID); !got.ClosedBySessionEnd() {
		t.Fatalf("reprojected call = %s %q", got.State, got.OutcomeReason)
	}
}

// olderReducerStore reads one call as a daemon from before the marker stored
// it: the later system close shown as the outcome, over a real outcome stored
// before it.
type olderReducerStore struct {
	Store
	callID      string
	reprojected []string
}

func (s *olderReducerStore) ListDecisionCallsByState(ctx context.Context, state domain.DecisionCallState, limit int) ([]domain.DecisionCall, error) {
	calls, err := s.Store.ListDecisionCallsByState(ctx, state, limit)
	for i := range calls {
		if calls[i].ID == s.callID {
			calls[i].Outcome, calls[i].OutcomeReason = domain.DecisionSessionEndedOutcome, ""
		}
	}
	return calls, err
}

func (s *olderReducerStore) ReprojectDecisionCall(ctx context.Context, id string) (domain.DecisionCall, bool, error) {
	s.reprojected = append(s.reprojected, id)
	return s.Store.ReprojectDecisionCall(ctx, id)
}

func TestBackfillReprojectsAStoredCloseThatARealOutcomeOutranks(t *testing.T) {
	fixture := newDecisionService(t)
	ctx := context.Background()
	call := deliveredAnswer(t, fixture, fixture.w1, fixture.w1)
	// The person recorded the real outcome on a linked machine; this machine's close for
	// the same answer is stamped after it.
	if _, err := fixture.service.RecordOutcome(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, OutcomeInput{Text: "Shipped in PR 9"}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.write(ctx, domain.DecisionEntry{
		CallID: call.ID, Kind: domain.DecisionKindOutcome, AuthorKind: domain.DecisionAuthorSystem,
	}, domain.DecisionOutcomePayload{ForEntry: call.StandingEntryID, Text: domain.DecisionSessionEndedOutcome, Reason: domain.DecisionOutcomeSessionEnded}); err != nil {
		t.Fatal(err)
	}
	other := deliveredAnswer(t, fixture, fixture.w2, fixture.w2)
	if _, err := fixture.service.RecordOutcome(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, other.ID, OutcomeInput{Text: "Done by hand"}); err != nil {
		t.Fatal(err)
	}

	older := &olderReducerStore{Store: fixture.store, callID: call.ID}
	changed, err := New(Deps{Store: older, HostID: "h_a"}).BackfillSessionEndedCloses(ctx)
	if err != nil || changed != 1 || len(older.reprojected) != 1 || older.reprojected[0] != call.ID {
		t.Fatalf("changed=%d reprojected=%v err=%v; want only %s", changed, older.reprojected, err, call.ID)
	}
	if got := storedCall(t, fixture, call.ID); got.Outcome != "Shipped in PR 9" || got.OutcomeReason != "" {
		t.Fatalf("call = %q reason %q; want the real outcome", got.Outcome, got.OutcomeReason)
	}
}
