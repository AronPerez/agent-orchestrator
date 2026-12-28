package daemon

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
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

func TestAManagerChangeRoutesItsReportsAndTellsBothSessions(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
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
	worker, manager := session("Docs"), session("Lead")
	filed, err := reportsvc.New(reportsvc.Deps{Store: store}).Create(ctx, reportsvc.CreateInput{SessionID: worker, State: domain.ReportCheckpoint, Note: "Half way"})
	if err != nil {
		t.Fatal(err)
	}

	paused := false
	arrived, woken, notices := make(chan domain.ReportRecord, 4), make(chan struct{}, 4), make(managerNotices, 4)
	changes := newManagerChanges(ctx, managerChangeDeps{
		store: store, sessions: notices,
		exclusive: func(_ context.Context, fn func()) error {
			paused = true
			fn()
			paused = false
			return nil
		},
		arrived: func(_ context.Context, rec domain.ReportRecord) {
			if !paused {
				t.Error("a moved report was routed while it could be claimed")
			}
			arrived <- rec
		},
		wake: func() { woken <- struct{}{} },
		log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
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
	receive(t, woken)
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

// Only a chat that has no message for a failed delivery proves that nothing arrived.
func TestAFailedReportDeliverySaysWhetherAnythingWasHandedOver(t *testing.T) {
	for name, tc := range map[string]struct {
		mode  domain.SessionMode
		turns chatTurns
		want  bool
	}{
		"chat without the message": {mode: domain.SessionModeChat, want: true},
		"chat with the message":    {mode: domain.SessionModeChat, turns: chatTurns{recorded: true}},
		"chat that cannot be read": {mode: domain.SessionModeChat, turns: chatTurns{err: errors.New("busy")}},
		"terminal":                 {mode: domain.SessionModeTUI},
	} {
		t.Run(name, func(t *testing.T) {
			delivery := reportSemanticDelivery{
				sessions:  &reportDeliverySession{sendErr: errors.New("refused")},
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
