package daemon

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	swarmsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/swarm"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

type apiFailure string

func (f apiFailure) Error() string { return string(f) }
func (f apiFailure) APIError() (int, string, string) {
	return http.StatusNotFound, string(f), string(f)
}

func TestSwarmReader(t *testing.T) {
	reader := &swarmReader{read: func(r *http.Request, _ http.Handler, session, turn string, _ domain.StaffingReader, _ domain.QueuedWorkReader, turnless domain.TurnlessWorkReader) (domain.TaskStatus, error) {
		if turnless != nil {
			t.Error("the record holds a done goal open itself, so its reads take no turnless reader")
		}
		if session == "live" {
			return domain.TaskStatus{Phase: turn, Harness: map[bool]string{true: "worker", false: "goal"}[domain.IsWorkerRead(r.Context())]}, nil
		}
		return domain.TaskStatus{}, apiFailure(session)
	}}
	ctx := context.Background()

	if got, err := reader.Goal(ctx, "live", "turn-1"); err != nil || got.Harness != "goal" || got.Phase != "turn-1" {
		t.Fatalf("goal read = %+v, %v", got, err)
	}
	if got, err := reader.Worker(ctx, "live"); err != nil || got.Harness != "worker" {
		t.Fatalf("worker read = %+v, %v", got, err)
	}
	if _, err := reader.Worker(ctx, "SESSION_NOT_FOUND"); !errors.Is(err, swarmsvc.ErrSessionGone) {
		t.Fatalf("deleted session = %v", err)
	}
	if _, err := reader.Goal(ctx, "CHAT_NOT_FOUND", "turn-1"); err == nil || errors.Is(err, swarmsvc.ErrSessionGone) {
		t.Fatalf("another failure = %v", err)
	}
}

// A daemon started without a task status function, as by backend/main.go, still
// answers a feed from the stored turns.
func TestAFeedIsReadWithoutATaskStatus(t *testing.T) {
	ctx, at := context.Background(), time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	reader := &swarmReader{}
	if _, err := reader.Goal(ctx, "boss", "goal"); err == nil || errors.Is(err, swarmsvc.ErrSessionGone) {
		t.Fatalf("read with no task status = %v", err)
	}

	store := sqlitetest.MustOpen(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(store.UpsertProject(ctx, domain.ProjectRecord{ID: "shop", Path: t.TempDir(), RegisteredAt: at}))
	boss, err := store.CreateSession(ctx, domain.SessionRecord{
		ProjectID: "shop", Kind: domain.KindOrchestrator, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeChat,
		ProvisionState: domain.SessionProvisionProvisioning, CreatedAt: at, UpdatedAt: at,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: at},
	})
	must(err)
	conv, err := store.CreateConversation(ctx, "conv", domain.ConversationScopeSession, "shop", boss.ID, at)
	must(err)
	_, err = store.AppendUserMessage(ctx, conv.ID, boss.ID, "generation", domain.ConversationMessage{
		ID: "message", ClientMessageID: domain.GoalMessageIDPrefix + "goal", Role: domain.MessageRoleUser,
		Origin: domain.MessageOriginHuman, Text: "do it",
	}, "goal", at)
	must(err)
	_, err = store.CreateReport(ctx, domain.ReportRecord{
		ID: "rpt", SessionID: boss.ID, ProjectID: "shop", State: domain.ReportCheckpoint, Note: "planning",
		CreatedAt: at.Add(time.Second), DeliveryState: domain.ReportPending, AvailableAt: at, RepeatCount: 1,
	})
	must(err)

	svc := swarmsvc.New(swarmsvc.Deps{Store: store, Reader: reader})
	page, err := svc.List(ctx, "", domain.SwarmFilter{ProjectID: "shop"}, "")
	must(err)
	if len(page.Swarms) != 1 {
		t.Fatalf("swarms = %+v", page.Swarms)
	}
	feed, err := svc.Feed(ctx, "", "shop", page.Swarms[0].ID, "", 0)
	must(err)
	if len(feed.Entries) != 1 || feed.Entries[0].Text != "planning" {
		t.Fatalf("feed = %+v", feed.Entries)
	}
}

type copierFunc func(func(context.Context, domain.SessionID))

func (f copierFunc) SetBeforeDelete(copyOut func(context.Context, domain.SessionID)) { f(copyOut) }

// A delete can only copy once the reader has the routes to read through.
func TestSwarmRecordCopiesBeforeADelete(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	reader := &swarmReader{read: func(*http.Request, http.Handler, string, string, domain.StaffingReader, domain.QueuedWorkReader, domain.TurnlessWorkReader) (domain.TaskStatus, error) {
		return domain.TaskStatus{}, nil
	}}
	svc := swarmsvc.New(swarmsvc.Deps{Store: sqlitetest.MustOpen(t), Reader: reader})
	var wired func(context.Context, domain.SessionID)
	ready := false
	done := startSwarmRecord(ctx, svc, reader, http.NotFoundHandler(), copierFunc(func(copyOut func(context.Context, domain.SessionID)) {
		wired, ready = copyOut, reader.root != nil
	}))
	cancel()
	<-done
	if wired == nil || !ready {
		t.Fatalf("copy wired = %v, with the routes set = %v", wired != nil, ready)
	}
}
