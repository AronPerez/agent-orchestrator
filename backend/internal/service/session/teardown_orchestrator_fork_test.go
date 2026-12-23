package session

import (
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	projectsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/project"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

type hangingChat struct {
	sessionmanager.ChatLauncher
	hung map[domain.SessionID]bool
}

func (c hangingChat) StopChat(_ context.Context, id domain.SessionID) error {
	if c.hung[id] {
		return errors.New("host unreachable")
	}
	return nil
}

func (hangingChat) HasLiveChatController(domain.SessionID) bool { return false }

// addProjectWithSessions adds a Git project with a worker, orchestrator and worker.
func addProjectWithSessions(t *testing.T, st *sqlite.Store, projects projectsvc.Manager) (string, projectsvc.Project, []domain.SessionRecord) {
	t.Helper()
	ctx := context.Background()
	repo := t.TempDir()
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--allow-empty", "-m", "init"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	project, err := projects.Add(ctx, projectsvc.AddInput{Path: repo})
	if err != nil {
		t.Fatal(err)
	}
	var recs []domain.SessionRecord
	for _, kind := range []domain.SessionKind{domain.KindWorker, domain.KindOrchestrator, domain.KindWorker} {
		rec, err := st.CreateSession(ctx, domain.SessionRecord{
			ProjectID: project.ID, Kind: kind, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeChat,
			CreatedAt: time.Now(), UpdatedAt: time.Now(),
			Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: time.Now()},
		})
		if err != nil {
			t.Fatal(err)
		}
		recs = append(recs, rec)
	}
	return repo, project, recs
}

func TestRemovingAProjectWhoseOrchestratorWillNotStopEndsNothing(t *testing.T) {
	ctx := context.Background()
	st := sqlitetest.MustOpen(t)
	chat := hangingChat{hung: map[domain.SessionID]bool{}}
	sessions := &Service{store: st, manager: sessionmanager.New(sessionmanager.Deps{
		Store: st, Chat: chat, Lifecycle: lifecycle.New(st, nil), DataDir: t.TempDir(),
	})}
	projects := projectsvc.NewWithDeps(projectsvc.Deps{Store: st, Sessions: sessions})

	repo, project, recs := addProjectWithSessions(t, st, projects)
	orchestrator := recs[1].ID
	requireEnded := func(step string, ended bool) {
		t.Helper()
		for _, rec := range recs {
			got, _, err := st.GetSession(ctx, rec.ID)
			if err != nil || got.IsTerminated != ended {
				t.Errorf("%s: %s %s terminated = %v (%v), want %v", step, rec.Kind, rec.ID, got.IsTerminated, err, ended)
			}
		}
	}

	chat.hung[orchestrator] = true
	var refused *apierr.Error
	if _, err := projects.Remove(ctx, project.ID); !errors.As(err, &refused) || refused.Code != "CHAT_RECOVERY_INCONCLUSIVE" {
		t.Errorf("remove = %v, want CHAT_RECOVERY_INCONCLUSIVE", err)
	}
	requireEnded("refused", false)
	if _, err := projects.Add(ctx, projectsvc.AddInput{Path: repo}); !errors.As(err, &refused) || refused.Code != "PATH_ALREADY_REGISTERED" {
		t.Errorf("add the same path again = %v, want PATH_ALREADY_REGISTERED", err)
	}

	chat.hung[orchestrator] = false
	if _, err := projects.Remove(ctx, project.ID); err != nil {
		t.Fatalf("second remove, after the agent ended: %v", err)
	}
	requireEnded("removed", true)
	if row, _, err := st.GetProject(ctx, string(project.ID)); err != nil || row.ArchivedAt.IsZero() {
		t.Errorf("project archived = %v (%v), want removed", row.ArchivedAt, err)
	}
}
