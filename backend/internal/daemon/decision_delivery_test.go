package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	decisionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/decision"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

type fakeDecisionSessionSender struct {
	id         domain.SessionID
	message    string
	deliveryID string
	at         time.Time
	err        error
}

func TestDecisionSyncStartupLocalOnly(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	store := sqlitetest.MustOpen(t)
	dir := t.TempDir()
	secrets, err := decisionsync.LoadPeerSecrets(decisionsync.PeerSecretsPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	if err := secrets.Put(decisionsync.StoredPeer{HostID: "h_saved", URL: "http://saved.invalid", DeviceID: "dev_saved", Token: "synthetic"}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertDecisionSyncPeer(context.Background(), domain.DecisionSyncPeer{HostID: "h_saved", URL: "http://saved.invalid", Direction: domain.DecisionSyncOutbound, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	service := decisionsvc.New(decisionsvc.Deps{Store: store, HostID: "h_test"})
	local := startDecisionSync(context.Background(), dir, true, store, service, "h_test", nil, log)
	if local == nil || local.peers == nil || local.server != nil || local.scheduler != nil || local.repairer != nil {
		t.Fatal("Local only must keep peer management without decision exchange")
	}
	local.changed()
	router := chi.NewRouter()
	router.Route("/api/v1", (&controllers.DecisionPeersController{Svc: decisionsync.PeerService{Peers: local.peers}}).Register)
	request := func(method, path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		return rec
	}
	if rec := request(http.MethodGet, "/api/v1/decision-peers", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "h_saved") {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	for path, body := range map[string]string{
		"/api/v1/decision-peers":      `{"url":"http://saved.invalid","credential":"synthetic"}`,
		"/api/v1/decision-peers/sync": `{"hostId":"h_saved"}`,
	} {
		if rec := request(http.MethodPost, path, body); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "LOCAL_ONLY") {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	if rec := request(http.MethodDelete, "/api/v1/decision-peers/h_saved", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("unlink saved: %d %s", rec.Code, rec.Body)
	}
	if rec := request(http.MethodDelete, "/api/v1/decision-peers/h_saved", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unlink missing: %d %s", rec.Code, rec.Body)
	}
	remaining, err := decisionsync.LoadPeerSecrets(decisionsync.PeerSecretsPath(dir))
	if err != nil || len(remaining.List()) != 0 {
		t.Fatalf("unlinked token persisted: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt := startDecisionSync(ctx, t.TempDir(), false, store, service, "h_test", nil, log)
	if rt == nil || rt.server == nil || rt.scheduler == nil {
		t.Fatal("normal startup did not start decision sync")
	}
	t.Cleanup(func() { cancel(); <-rt.done })
	select {
	case <-rt.done:
		t.Fatal("normal decision sync stopped before shutdown")
	default:
	}
	cancel()
	select {
	case <-rt.done:
	case <-time.After(2 * time.Second):
		t.Fatal("decision sync did not stop")
	}
}

func (s *fakeDecisionSessionSender) DeliverDecisionAnswer(_ context.Context, id domain.SessionID, message, deliveryID string, at time.Time) error {
	s.id, s.message, s.deliveryID, s.at = id, message, deliveryID, at
	return s.err
}

func TestDecisionMessengerSendsAsThePersonAndNamesEndedSessions(t *testing.T) {
	at := time.Date(2026, 11, 17, 12, 30, 0, 0, time.UTC)
	sender := &fakeDecisionSessionSender{}
	messenger := decisionMessenger{sessions: sender}
	if err := messenger.DeliverAsPerson(context.Background(), "w-1", "hello", "dent-1", at); err != nil {
		t.Fatal(err)
	}
	if sender.id != "w-1" || sender.message != "hello" || sender.deliveryID != "dent-1" || !sender.at.Equal(at) {
		t.Fatalf("send = %+v", sender)
	}

	for _, ended := range []error{sessionmanager.ErrNotFound, sessionmanager.ErrTerminated, sessionmanager.ErrAgentExited} {
		sender.err = fmt.Errorf("send failed: %w", ended)
		err := messenger.DeliverAsPerson(context.Background(), "w-1", "hello", "dent-1", at)
		if !errors.Is(err, decisionsvc.ErrSessionEnded) || !errors.Is(err, ended) {
			t.Errorf("DeliverAsPerson(%v) = %v, want ErrSessionEnded wrapping source", ended, err)
		}
	}

	busy := errors.New("composer busy")
	sender.err = busy
	if err := messenger.DeliverAsPerson(context.Background(), "w-1", "hello", "dent-1", at); !errors.Is(err, busy) || errors.Is(err, decisionsvc.ErrSessionBusy) || errors.Is(err, decisionsvc.ErrSessionEnded) {
		t.Fatalf("DeliverAsPerson(other) = %v", err)
	}

	sender.err = fmt.Errorf("send failed: %w", sessionmanager.ErrResumeInProgress)
	if err := messenger.DeliverAsPerson(context.Background(), "w-1", "hello", "dent-1", at); !errors.Is(err, sessionmanager.ErrResumeInProgress) || !errors.Is(err, decisionsvc.ErrSessionBusy) || errors.Is(err, decisionsvc.ErrSessionEnded) {
		t.Errorf("DeliverAsPerson(resuming) = %v, want ErrSessionBusy wrapping ErrResumeInProgress", err)
	}

	sender.err = fmt.Errorf("send failed: %w", sessionmanager.ErrOperationInProgress)
	if err := messenger.DeliverAsPerson(context.Background(), "w-1", "hello", "dent-1", at); !errors.Is(err, sessionmanager.ErrOperationInProgress) || !errors.Is(err, decisionsvc.ErrSessionBusy) || errors.Is(err, decisionsvc.ErrSessionEnded) {
		t.Errorf("DeliverAsPerson(changing) = %v, want ErrSessionBusy wrapping ErrOperationInProgress", err)
	}

	sender.err = fmt.Errorf("send failed: %w", sessionmanager.ErrDeliveryUnconfirmed)
	if err := messenger.DeliverAsPerson(context.Background(), "w-1", "hello", "dent-1", at); !errors.Is(err, ports.ErrDeliveryUnconfirmed) || errors.Is(err, decisionsvc.ErrSessionEnded) {
		t.Fatalf("DeliverAsPerson(unconfirmed) = %v, want ambiguous ErrDeliveryUnconfirmed", err)
	}
}

type heldDecisionSessions struct {
	refusals map[domain.SessionID]error
	held     map[domain.SessionID]bool
	heldErr  error
	sent     []domain.SessionID
}

func (s *heldDecisionSessions) DeliverDecisionAnswer(_ context.Context, id domain.SessionID, _, _ string, _ time.Time) error {
	if err := s.refusals[id]; err != nil {
		return fmt.Errorf("send %s: %w", id, err)
	}
	s.sent = append(s.sent, id)
	return nil
}

func (s *heldDecisionSessions) DecisionAnswerHeld(ctx context.Context, id domain.SessionID) (bool, error) {
	return ctx.Err() == nil && s.held[id], s.heldErr
}

func (*heldDecisionSessions) DecisionAnswerUnsent(ctx context.Context, _ domain.SessionID, _, _ string) (bool, error) {
	return ctx.Err() == nil, nil
}

func TestDecisionMessengerCountsARefusalAsBusyOnlyWhileAnOperationHoldsTheSession(t *testing.T) {
	unconfirmed := fmt.Errorf("%w: %w", sessionmanager.ErrDeliveryUnconfirmed, context.DeadlineExceeded)
	readFailed := errors.New("read failed")
	for _, tc := range []struct {
		name    string
		refusal error
		held    bool
		busy    bool
		heldErr error
	}{
		{"no controller, held", chatsvc.ErrNoController, true, true, nil},
		{"hand-off, held", chatsvc.ErrControllerHandoff, true, true, nil},
		{"timeout, held", context.DeadlineExceeded, true, true, nil},
		{"no controller", chatsvc.ErrNoController, false, false, nil},
		{"hand-off", chatsvc.ErrControllerHandoff, false, false, nil},
		{"timeout", context.DeadlineExceeded, false, false, nil},
		{"unconfirmed timeout, held", unconfirmed, true, false, nil},
		{"another failure, held", errors.New("disk full"), true, false, nil},
		{"no controller, held but the read failed", chatsvc.ErrNoController, true, false, readFailed},
		{"timeout, held but the read failed", context.DeadlineExceeded, true, false, readFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sessions := &heldDecisionSessions{
				refusals: map[domain.SessionID]error{"w-1": tc.refusal},
				held:     map[domain.SessionID]bool{"w-1": tc.held},
				heldErr:  tc.heldErr,
			}
			attempt, cancel := context.WithCancel(context.Background())
			if errors.Is(tc.refusal, context.DeadlineExceeded) {
				cancel()
			}
			defer cancel()
			err := decisionMessenger{sessions: sessions}.DeliverAsPerson(attempt, "w-1", "hello", "dent-1", time.Now())
			if !errors.Is(err, tc.refusal) || errors.Is(err, decisionsvc.ErrSessionBusy) != tc.busy || errors.Is(err, decisionsvc.ErrSessionEnded) || errors.Is(err, readFailed) != (tc.heldErr != nil) {
				t.Fatalf("DeliverAsPerson() = %v, want busy=%v wrapping the refusal and any read error", err, tc.busy)
			}
		})
	}
}

type answeredDecision struct {
	store               *sqlite.Store
	orchestrator, owner domain.SessionRecord
	call                domain.DecisionCall
	start               time.Time
	watchStart          func(domain.ProjectID) func() bool
}

func newAnsweredDecision(t *testing.T, orchestratorState domain.ActivityState) answeredDecision {
	t.Helper()
	ctx := context.Background()
	store := sqlitetest.MustOpen(t)
	now := time.Now().UTC()
	if err := store.UpsertProject(ctx, domain.ProjectRecord{ID: "shop", Path: t.TempDir(), RegisteredAt: now}); err != nil {
		t.Fatal(err)
	}
	create := func(kind domain.SessionKind, state domain.ActivityState) domain.SessionRecord {
		record, err := store.CreateSession(ctx, domain.SessionRecord{
			ProjectID: "shop", Kind: kind, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
			Activity: domain.Activity{State: state, LastActivityAt: now}, CreatedAt: now, UpdatedAt: now,
		})
		if err != nil {
			t.Fatal(err)
		}
		return record
	}
	orchestrator := create(domain.KindOrchestrator, orchestratorState)
	owner := create(domain.KindWorker, domain.ActivityIdle)
	decisions := decisionsvc.New(decisionsvc.Deps{Store: store, HostID: "h_a", MachineLabel: func() string { return "machine" }})
	call, err := decisions.Raise(ctx, decisionsvc.Actor{Session: owner.ID}, decisionsvc.RaiseInput{
		Title: "Which colour?", Context: "Pick one.",
		Options: []domain.DecisionOption{
			{Label: "Blue", Consequence: "It is blue.", Recommended: true},
			{Label: "Green", Consequence: "It is green."},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decisions.Answer(ctx, decisionsvc.Actor{Surface: domain.RequestSurfaceCLI}, call.ID, decisionsvc.AnswerInput{
		Choice: domain.DecisionChoiceOption, Option: 1,
	}); err != nil {
		t.Fatal(err)
	}
	return answeredDecision{store: store, orchestrator: orchestrator, owner: owner, call: call, start: now}
}

func (d answeredDecision) deliverer(sessions decisionMessageSession) func(*testing.T, time.Duration, int) {
	clock := d.start
	deliverer := decisionsvc.NewDeliverer(decisionsvc.DelivererDeps{
		Store: d.store, Messenger: decisionMessenger{sessions: sessions}, HostID: "h_a",
		Now: func() time.Time { return clock }, Log: slog.New(slog.DiscardHandler),
		WatchOrchestratorStart: d.watchStart,
	})
	return func(t *testing.T, at time.Duration, wantPending int) {
		t.Helper()
		clock = d.start.Add(at)
		if pending, err := deliverer.RunDue(context.Background()); err != nil || pending != wantPending {
			t.Fatalf("RunDue() at %s = %d, %v, want %d", at, pending, err, wantPending)
		}
	}
}

func (d answeredDecision) chat() chatLauncher {
	return chatLauncher{svc: chatsvc.New(chatsvc.Options{Store: d.store, Sessions: d.store})}
}

func (d answeredDecision) wantDeliveredTo(t *testing.T, sent []domain.SessionID, want domain.SessionID) {
	t.Helper()
	stored, _, err := d.store.GetDecisionCall(context.Background(), d.call.ID)
	if err != nil || !slices.Equal(sent, []domain.SessionID{want}) || stored.Delivery != domain.DecisionDeliverySent || stored.DeliveredTo != want {
		t.Fatalf("sent=%v stored=%+v err=%v, want only %s", sent, stored, err, want)
	}
}

func TestAnswerForAHeldSessionReachesOneRecipientOnce(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		ownerReturns, orchestratorIsBack bool
		toOwner                          bool
	}{
		{"the asking session returns first", true, false, true},
		{"the orchestrator returns first", false, true, false},
		{"both can take it", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newAnsweredDecision(t, domain.ActivityExited)
			sessions := &heldDecisionSessions{refusals: map[domain.SessionID]error{}, held: map[domain.SessionID]bool{d.owner.ID: true}}
			run := d.deliverer(sessions)
			pass := func(at time.Duration, refusal error, wantPending int) {
				t.Helper()
				sessions.refusals[d.owner.ID] = refusal
				run(t, at, wantPending)
			}
			pass(0, chatsvc.ErrNoController, 1)
			pass(3*time.Minute, sessionmanager.ErrOperationInProgress, 1)
			pass(6*time.Minute, chatsvc.ErrControllerHandoff, 1)
			pass(10*time.Minute-time.Second, context.DeadlineExceeded, 1)
			pass(10*time.Minute, chatsvc.ErrNoController, 1)
			if stored, _, err := d.store.GetDecisionCall(context.Background(), d.call.ID); err != nil || stored.Delivery != domain.DecisionDeliveryPending || len(sessions.sent) != 0 {
				t.Fatalf("with no recipient: delivery=%q sent=%v err=%v", stored.Delivery, sessions.sent, err)
			}

			if tc.orchestratorIsBack {
				d.orchestrator.Activity.State = domain.ActivityIdle
				if err := d.store.UpdateSession(context.Background(), d.orchestrator); err != nil {
					t.Fatal(err)
				}
			}
			refusal := chatsvc.ErrNoController
			if tc.ownerReturns {
				refusal, sessions.held[d.owner.ID] = nil, false
			}
			pass(11*time.Minute, refusal, 0)
			pass(12*time.Minute, nil, 0)

			want := d.orchestrator.ID
			if tc.toOwner {
				want = d.owner.ID
			}
			d.wantDeliveredTo(t, sessions.sent, want)
		})
	}
}

type ownerThroughManager struct {
	*sessionmanager.Manager
	owner   domain.SessionID
	sent    *[]domain.SessionID
	refusal error
}

func (s ownerThroughManager) DeliverDecisionAnswer(ctx context.Context, id domain.SessionID, message, deliveryID string, at time.Time) error {
	if id == s.owner {
		if s.refusal != nil {
			return s.refusal
		}
		return s.Manager.DeliverDecisionAnswer(ctx, id, message, deliveryID, at)
	}
	*s.sent = append(*s.sent, id)
	return nil
}

type unstoppableChat struct{ chatLauncher }

func (unstoppableChat) StopChat(context.Context, domain.SessionID) error {
	return errors.New("host remains alive")
}

var errUnreadableTransition = errors.New("read failed")

type unreadableTransitions struct{ *sqlite.Store }

func (unreadableTransitions) GetActiveSessionInterfaceTransition(context.Context, domain.SessionID) (domain.SessionInterfaceTransition, bool, error) {
	return domain.SessionInterfaceTransition{}, false, errUnreadableTransition
}

func quarantineSession(t *testing.T, store *sqlite.Store, id domain.SessionID) {
	t.Helper()
	ctx, now := context.Background(), time.Now().UTC()
	transition := domain.SessionInterfaceTransition{
		ID: "stuck", SessionID: id, SourceMode: domain.SessionModeTUI, TargetMode: domain.SessionModeChat,
		Policy: domain.SessionInterfaceTransitionDrain, HistoryPolicy: domain.SessionInterfaceTransitionHistoryStrict,
		Phase: domain.SessionInterfaceTransitionTargetStarting, CreatedAt: now, UpdatedAt: now,
	}
	if _, created, err := store.CreateSessionInterfaceTransition(ctx, transition); err != nil || !created {
		t.Fatalf("seed transition: %v %v", created, err)
	}
	if moved, err := store.AdvanceSessionInterfaceTransition(ctx, transition.ID, transition.Phase, transition.Phase, "", "TARGET_STOP_UNCONFIRMED", "", now); err != nil || !moved {
		t.Fatalf("quarantine: %v %v", moved, err)
	}
}

func TestAnswerForAQuarantinedSessionReachesTheOrchestrator(t *testing.T) {
	for name, restarted := range map[string]bool{"on the running daemon": false, "after a restart": true} {
		t.Run(name, func(t *testing.T) {
			d := newAnsweredDecision(t, domain.ActivityIdle)
			quarantineSession(t, d.store, d.owner.ID)
			manager := sessionmanager.New(sessionmanager.Deps{
				Store: d.store, Logger: slog.New(slog.DiscardHandler),
				Chat: unstoppableChat{d.chat()},
			})
			if restarted {
				if err := manager.ReconcileStartupSafety(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			var sent []domain.SessionID
			sessions := ownerThroughManager{Manager: manager, owner: d.owner.ID, sent: &sent}
			err := decisionMessenger{sessions: sessions}.DeliverAsPerson(context.Background(), d.owner.ID, "hello", "dent-1", time.Now())
			if !errors.Is(err, chatsvc.ErrNoController) || !errors.Is(err, decisionsvc.ErrSessionBusy) {
				t.Fatalf("DeliverAsPerson() = %v, want busy wrapping the chat refusal", err)
			}

			pass := d.deliverer(sessions)
			pass(t, 0, 1)
			pass(t, 10*time.Minute-time.Second, 1)
			if len(sent) != 0 {
				t.Fatalf("handed over before the limit: %v", sent)
			}
			pass(t, 10*time.Minute, 0)
			pass(t, 11*time.Minute, 0)
			d.wantDeliveredTo(t, sent, d.orchestrator.ID)
		})
	}
}

func TestATimeoutIsBusyOnlyWhenNothingWasSentUnderTheDeliveryID(t *testing.T) {
	for _, tc := range []struct {
		name     string
		recorded domain.TurnState
		handed   bool
		busy     bool
	}{
		{name: "nothing recorded", busy: true},
		{name: "recorded and failed before the provider", recorded: domain.TurnStateFailed, busy: true},
		{name: "recorded and handed to the provider", recorded: domain.TurnStateFailed, handed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, now := context.Background(), time.Now().UTC()
			d := newAnsweredDecision(t, domain.ActivityIdle)
			quarantineSession(t, d.store, d.owner.ID)
			conversation, err := d.store.CreateConversation(ctx, "conversation-1", domain.ConversationScopeSession, "shop", d.owner.ID, now)
			if err != nil {
				t.Fatal(err)
			}
			if tc.recorded != "" {
				if _, err := d.store.AppendUserMessage(ctx, conversation.ID, d.owner.ID, "generation-1", domain.ConversationMessage{
					ID: "message-1", Text: "hello", Origin: domain.MessageOriginAutomation, AuthoredByUser: true, ClientMessageID: "decision:dent-1",
				}, "turn-1", now); err != nil {
					t.Fatal(err)
				}
				if tc.handed {
					if err := d.store.MarkTurnDispatching(ctx, "turn-1"); err != nil {
						t.Fatal(err)
					}
					if err := d.store.MarkTurnProviderDeliveryAttempted(ctx, "turn-1"); err != nil {
						t.Fatal(err)
					}
				}
				if err := d.store.SettleTurnByID(ctx, "turn-1", tc.recorded, "send turn failed", now); err != nil {
					t.Fatal(err)
				}
			}
			sessions := ownerThroughManager{
				Manager: sessionmanager.New(sessionmanager.Deps{Store: d.store, Logger: slog.New(slog.DiscardHandler), Chat: d.chat()}),
				owner:   d.owner.ID, refusal: fmt.Errorf("send turn: %w", context.DeadlineExceeded),
			}
			err = decisionMessenger{sessions: sessions}.DeliverAsPerson(ctx, d.owner.ID, "hello", "dent-1", now)
			if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, decisionsvc.ErrSessionBusy) != tc.busy {
				t.Fatalf("DeliverAsPerson() = %v, want busy=%v wrapping the timeout", err, tc.busy)
			}
		})
	}
}

func TestARefusalIsNotBusyWithoutAReadableOperation(t *testing.T) {
	for _, tc := range []struct {
		name       string
		unreadable bool
	}{
		{"no operation", false},
		{"the transition record cannot be read", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newAnsweredDecision(t, domain.ActivityIdle)
			deps := sessionmanager.Deps{Store: d.store, Logger: slog.New(slog.DiscardHandler), Chat: d.chat()}
			if tc.unreadable {
				quarantineSession(t, d.store, d.owner.ID)
				deps.Store = unreadableTransitions{d.store}
			}
			messenger := decisionMessenger{sessions: sessionmanager.New(deps)}
			err := messenger.DeliverAsPerson(context.Background(), d.owner.ID, "hello", "dent-1", time.Now())
			if !errors.Is(err, chatsvc.ErrNoController) || errors.Is(err, decisionsvc.ErrSessionBusy) || errors.Is(err, errUnreadableTransition) != tc.unreadable {
				t.Fatalf("DeliverAsPerson() = %v, want the chat refusal, not busy, keeping any read error", err)
			}
		})
	}
}

// replacingSessions runs gap while the old orchestrator is retired and the new
// one does not exist yet.
type replacingSessions struct {
	*sessionmanager.Manager
	store       *sqlite.Store
	gap         func()
	spawnErr    error
	replacement domain.SessionID
}

func (*replacingSessions) Send(context.Context, domain.SessionID, string, *ports.SpawnAttachment) error {
	return nil
}

func (m *replacingSessions) RetireForReplacement(ctx context.Context, id domain.SessionID) error {
	record, _, err := m.store.GetSession(ctx, id)
	if err != nil {
		return err
	}
	record.IsTerminated = true
	return m.store.UpdateSession(ctx, record)
}

func (m *replacingSessions) RetireIdleForReplacement(ctx context.Context, id domain.SessionID) error {
	return m.RetireForReplacement(ctx, id)
}

func (*replacingSessions) InterfaceTransitionStatus(context.Context, domain.SessionID) (sessionmanager.InterfaceTransitionStatus, error) {
	return sessionmanager.InterfaceTransitionStatus{ReasonCode: "INTERFACE_HANDOFF_UNSUPPORTED"}, nil
}

func (*replacingSessions) SupportsChat(domain.AgentHarness) bool { return true }

func (*replacingSessions) CanRunInChat(context.Context, domain.AgentHarness) (bool, error) {
	return true, nil
}

func (m *replacingSessions) Spawn(ctx context.Context, cfg ports.SpawnConfig) (domain.SessionRecord, int, int, error) {
	m.gap()
	if m.spawnErr != nil {
		return domain.SessionRecord{}, 0, 0, m.spawnErr
	}
	now := time.Now().UTC()
	record, err := m.store.CreateSession(ctx, domain.SessionRecord{
		ProjectID: cfg.ProjectID, Kind: cfg.Kind, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: now}, CreatedAt: now, UpdatedAt: now,
	})
	m.replacement = record.ID
	return record, 0, 0, err
}

func TestAnswerDueWhileTheOrchestratorIsReplacedWaitsForTheNewOne(t *testing.T) {
	restart := func(ctx context.Context, svc *sessionsvc.Service) error {
		_, err := svc.SpawnOrchestrator(ctx, "shop", true, "", "")
		return err
	}
	moveToChat := func(ctx context.Context, svc *sessionsvc.Service) error {
		_, err := svc.EnsureChatOrchestrator(ctx, "shop", sessionsvc.EnsureChatInput{})
		return err
	}
	automationStart := func(ctx context.Context, svc *sessionsvc.Service) error {
		_, _, _, err := svc.Spawn(ctx, ports.SpawnConfig{ProjectID: "shop", Kind: domain.KindOrchestrator})
		return err
	}
	for _, tc := range []struct {
		name               string
		terminal, noneLeft bool
		start              func(context.Context, *sessionsvc.Service) error
		startErr           error
	}{
		{name: "restart orchestrator", start: restart},
		{name: "replacement to run in chat", terminal: true, start: moveToChat},
		{name: "start with no orchestrator left", noneLeft: true, start: automationStart},
		{name: "restart that fails", start: restart, startErr: errors.New("no worktree")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			d := newAnsweredDecision(t, domain.ActivityIdle)
			d.owner.IsTerminated = true
			if tc.terminal {
				old := d.orchestrator
				old.ID, old.Mode = "", domain.SessionModeTUI
				if _, err := d.store.CreateSession(ctx, old); err != nil {
					t.Fatal(err)
				}
			}
			d.orchestrator.IsTerminated = tc.terminal || tc.noneLeft
			for _, record := range []domain.SessionRecord{d.owner, d.orchestrator} {
				if err := d.store.UpdateSession(ctx, record); err != nil {
					t.Fatal(err)
				}
			}
			delivery := func() domain.DecisionDeliveryState {
				stored, _, err := d.store.GetDecisionCall(ctx, d.call.ID)
				if err != nil {
					t.Fatal(err)
				}
				return stored.Delivery
			}
			sessions := &heldDecisionSessions{}
			manager := &replacingSessions{
				Manager: sessionmanager.New(sessionmanager.Deps{Store: d.store, Logger: slog.New(slog.DiscardHandler)}),
				store:   d.store, spawnErr: tc.startErr,
			}
			svc := sessionsvc.NewWithDeps(sessionsvc.Deps{Manager: manager, Store: d.store})
			d.watchStart = svc.WatchOrchestratorStart
			run := d.deliverer(sessions)
			inGap := false
			manager.gap = func() {
				inGap = true
				run(t, 0, 1)
				if got := delivery(); got != domain.DecisionDeliveryPending {
					t.Fatalf("delivery between the orchestrators = %q", got)
				}
			}

			if err := tc.start(ctx, svc); !errors.Is(err, tc.startErr) || !inGap {
				t.Fatalf("start = %v, ran in the gap = %v", err, inGap)
			}
			run(t, time.Second, 0)
			run(t, 2*time.Second, 0)

			if tc.startErr != nil {
				if got := delivery(); got != domain.DecisionDeliveryNoSession || len(sessions.sent) != 0 {
					t.Fatalf("after a failed start: delivery=%q sent=%v", got, sessions.sent)
				}
				return
			}
			d.wantDeliveredTo(t, sessions.sent, manager.replacement)
		})
	}
}
