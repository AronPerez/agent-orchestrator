package daemon

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

type managerNotice struct {
	to       domain.SessionID
	text, id string
}

type managerNotices chan managerNotice

func (n managerNotices) SendWithClientMessageID(_ context.Context, id domain.SessionID, message, clientMessageID string) error {
	n <- managerNotice{id, message, clientMessageID}
	return nil
}

func managerChangeStore(t *testing.T) (*sqlite.Store, func(name string) domain.SessionID) {
	t.Helper()
	ctx := context.Background()
	store, err := sqlitetest.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now().UTC()
	if err := store.UpsertProject(ctx, domain.ProjectRecord{ID: "p", Path: t.TempDir(), RegisteredAt: now}); err != nil {
		t.Fatal(err)
	}
	session := func(name string) domain.SessionID {
		rec, err := store.CreateSession(ctx, domain.SessionRecord{
			ProjectID: "p", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeChat, DisplayName: name,
			Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: now}, CreatedAt: now, UpdatedAt: now,
		})
		if err != nil {
			t.Fatal(err)
		}
		return rec.ID
	}
	return store, session
}

func TestAManagerChangeRoutesItsReportsAndTellsBothSessions(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	store, session := managerChangeStore(t)
	worker, manager := session("Docs"), session("Lead")
	filed, err := reportsvc.New(reportsvc.Deps{Store: store}).Create(ctx, reportsvc.CreateInput{SessionID: worker, State: domain.ReportCheckpoint, Note: "Half way"})
	if err != nil {
		t.Fatal(err)
	}

	arrived, notices := make(chan domain.ReportRecord, 4), make(managerNotices, 4)
	coordinator := reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: store, Delivery: claimProbe{}})
	changes := newManagerChanges(managerChangeDeps{
		store: store, sessions: notices, reports: coordinator,
		arrived: func(_ context.Context, rec domain.ReportRecord) { arrived <- rec },
		log:     slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	delivering := coordinator.Start(ctx)
	defer func() { <-delivering }()
	done := changes.Start(ctx)
	defer func() {
		cancel()
		<-done
	}()
	if _, err := changes.Change(ctx, worker, manager); err != nil {
		t.Fatal(err)
	}

	if got := receive(t, arrived); got.ID != filed.ID || got.TargetSessionID != manager {
		t.Errorf("routed %+v, want the waiting report for its new manager", got)
	}
	toWorker, toManager := receive(t, notices), receive(t, notices)
	if toWorker.to != worker {
		toWorker, toManager = toManager, toWorker
	}
	if want := "Your manager changed. From now on you report to Lead (" + string(manager) + "). Your task stays the same."; toWorker.to != worker || toWorker.text != want {
		t.Errorf("worker was told %+v", toWorker)
	}
	if want := "Docs (" + string(worker) + ") now reports to you."; toManager.to != manager || toManager.text != want {
		t.Errorf("manager was told %+v", toManager)
	}
	if toWorker.id == "" || toWorker.id == toManager.id {
		t.Errorf("notices share the id %q", toWorker.id)
	}
}

func receive[T any, C ~chan T](t *testing.T, from C) T {
	t.Helper()
	select {
	case got := <-from:
		return got
	case <-time.After(10 * time.Second):
		t.Fatal("nothing arrived")
		panic("unreachable")
	}
}

type chatTurns struct {
	recorded bool
	err      error
}

func (chatTurns) DeliveredTurnID(context.Context, domain.SessionID, string) (string, bool, error) {
	return "", false, nil
}

func (c chatTurns) TurnForClientMessage(context.Context, domain.SessionID, string) (string, bool, error) {
	return "turn", c.recorded, c.err
}

var _ interface {
	TurnForClientMessage(context.Context, domain.SessionID, string) (string, bool, error)
} = (*chatsvc.Service)(nil)

// A chat without the message, or a terminal refusal made before typing, proves
// that nothing arrived. An ended terminal session does not: that error can also
// follow the typing.
func TestAFailedReportDeliverySaysWhetherAnythingWasHandedOver(t *testing.T) {
	refused := errors.New("refused")
	for name, tc := range map[string]struct {
		mode    domain.SessionMode
		turns   chatTurns
		sendErr error
		want    bool
	}{
		"chat without the message":                    {mode: domain.SessionModeChat, sendErr: refused, want: true},
		"chat with the message":                       {mode: domain.SessionModeChat, sendErr: refused, turns: chatTurns{recorded: true}},
		"chat that cannot be read":                    {mode: domain.SessionModeChat, sendErr: refused, turns: chatTurns{err: errors.New("busy")}},
		"chat with the message, in another operation": {mode: domain.SessionModeChat, sendErr: sessionmanager.ErrOperationInProgress, turns: chatTurns{recorded: true}},
		"terminal, unknown failure":                   {mode: domain.SessionModeTUI, sendErr: refused},
		"terminal waiting for a decision":             {mode: domain.SessionModeTUI, sendErr: errors.Errorf("send: %w", sessionmanager.ErrAwaitingDecision), want: true},
		"terminal still starting":                     {mode: domain.SessionModeTUI, sendErr: errors.Errorf("send: %w", sessionmanager.ErrStartupPending), want: true},
		"terminal in another operation":               {mode: domain.SessionModeTUI, sendErr: errors.Errorf("send: %w", sessionmanager.ErrOperationInProgress), want: true},
		"terminal that ended":                         {mode: domain.SessionModeTUI, sendErr: errors.Errorf("send: %w", sessionmanager.ErrTerminated)},
		"terminal, unconfirmed after typing": {mode: domain.SessionModeTUI, sendErr: errors.Errorf(
			"send: %w: confirmation: %w", sessionmanager.ErrDeliveryUnconfirmed, sessionmanager.ErrAwaitingDecision)},
	} {
		t.Run(name, func(t *testing.T) {
			delivery := reportSemanticDelivery{
				sessions:  &reportDeliverySession{sendErr: tc.sendErr},
				store:     reportDeliveryStore{rec: domain.SessionRecord{ID: "ao-1", Mode: tc.mode}},
				delivered: tc.turns,
			}
			_, err := delivery.Submit(context.Background(), "ao-1", "report", "report-batch:1")
			if err == nil || errors.Is(err, reportsvc.ErrNotHandedOver) != tc.want {
				t.Fatalf("Submit error = %v, nothing handed over = %v, want %v", err, !tc.want, tc.want)
			}
		})
	}
}

type claimProbe struct {
	submit func(domain.SessionID) error
}

func (p claimProbe) Submit(_ context.Context, id domain.SessionID, _, _ string) (string, error) {
	return "", p.submit(id)
}

func (claimProbe) Interrupt(context.Context, domain.SessionID) error { return nil }

// A refused batch moves while delivery goes on: the same pass must not send the report on before it was routed.
func TestAMovedReportIsRoutedBeforeItIsDelivered(t *testing.T) {
	ctx := context.Background()
	store, session := managerChangeStore(t)
	before, after, worker := session("Before"), session("After"), session("Docs")
	changed := func(manager domain.SessionID) {
		if _, err := store.ChangeSessionManager(ctx, domain.ManagerChange{Worker: worker, Manager: manager, At: time.Now().UTC(), NoticeID: "n-" + string(manager)}); err != nil {
			t.Fatal(err)
		}
	}
	changed(before)
	if _, err := reportsvc.New(reportsvc.Deps{Store: store}).Create(ctx, reportsvc.CreateInput{SessionID: worker, State: domain.ReportNeedsInput, Note: "Which one?"}); err != nil {
		t.Fatal(err)
	}
	var steps []string
	coordinator := reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: store, Delivery: claimProbe{submit: func(id domain.SessionID) error {
		if id == before {
			changed(after)
			return reportsvc.ErrOrchestratorBusy
		}
		steps = append(steps, "sent")
		return nil
	}}})
	newManagerChanges(managerChangeDeps{
		store: store, sessions: make(managerNotices, 8), reports: coordinator,
		arrived: func(context.Context, domain.ReportRecord) { steps = append(steps, "routed") },
	})
	if _, err := coordinator.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(steps, []string{"routed", "sent"}) {
		t.Fatalf("steps = %v, want the report routed, then sent", steps)
	}
}

func TestTheFirstReportOfAWorkerGoesToTheManagerItWasStartedFor(t *testing.T) {
	ctx := context.Background()
	store, session := managerChangeStore(t)
	starter, manager := session("Starter"), session("Lead")
	now := time.Now().UTC()
	for name, start := range map[string]domain.SessionRecord{
		"started by a session": {ParentSessionID: starter},
		"started by a person":  {StartedByUser: true},
	} {
		start.ProjectID, start.Kind, start.Harness, start.Mode = "p", domain.KindWorker, domain.HarnessClaudeCode, domain.SessionModeChat
		start.ManagerSessionID, start.CreatedAt, start.UpdatedAt = manager, now, now
		start.Activity = domain.Activity{State: domain.ActivityIdle, LastActivityAt: now}
		worker, err := store.CreateSession(ctx, start)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := reportsvc.New(reportsvc.Deps{Store: store}).Create(ctx, reportsvc.CreateInput{SessionID: worker.ID, State: domain.ReportNeedsInput, Note: "Which one?"}); err != nil {
			t.Fatal(err)
		}
		var sent []domain.SessionID
		coordinator := reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: store, Delivery: claimProbe{submit: func(id domain.SessionID) error {
			sent = append(sent, id)
			return nil
		}}})
		if _, err := coordinator.RunDue(ctx); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(sent, []domain.SessionID{manager}) {
			t.Errorf("%s: report sent to %v, want %s", name, sent, manager)
		}
	}
	if notices, err := store.ListManagerChangeNotices(ctx); err != nil || len(notices) != 0 {
		t.Errorf("a start sent notices of a change: %+v, %v", notices, err)
	}
}
