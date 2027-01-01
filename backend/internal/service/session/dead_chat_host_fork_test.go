//go:build !windows

package session

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/automation"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	projectsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/project"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

// TestMain lets the test binary be the chat host of the tests that kill a real one.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "chat-host" {
		if err := persistenthost.RunCommand(context.Background(), os.Args[2:]); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// restartedChat is a real chat service with no controller, as after a daemon restart.
type restartedChat struct {
	sessionmanager.ChatLauncher
	chat *chatsvc.Service
}

func (c restartedChat) StopChat(ctx context.Context, id domain.SessionID) error {
	return c.chat.StopChat(ctx, id)
}

func (restartedChat) HasLiveChatController(domain.SessionID) bool { return false }

func newServiceOverChatHosts(t *testing.T, st *sqlite.Store, hosts string) *Service {
	t.Helper()
	chat := chatsvc.New(chatsvc.Options{
		Store: st, Sessions: st,
		StopProviderHost: func(ctx context.Context, id domain.SessionID) error {
			return persistenthost.Shutdown(ctx, hosts, string(id))
		},
	})
	return &Service{store: st, manager: sessionmanager.New(sessionmanager.Deps{
		Store: st, Chat: restartedChat{chat: chat}, Lifecycle: lifecycle.New(st, nil), DataDir: t.TempDir(),
	})}
}

// killRealChatHost starts a real chat host for a session and kills it outright.
func killRealChatHost(t *testing.T, hosts string, id domain.SessionID) {
	t.Helper()
	transport, err := persistenthost.ConnectOrStart(context.Background(), persistenthost.Config{
		SessionID: string(id), DataDir: hosts, Workdir: t.TempDir(), Env: os.Environ(), Argv: []string{"/bin/cat"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = transport.Stdin.Close() })
	b, err := os.ReadFile(filepath.Join(hosts, "chat-hosts", string(id), "host.json"))
	if err != nil {
		t.Fatal(err)
	}
	var host persistenthost.Descriptor
	if err := json.Unmarshal(b, &host); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(host.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(15 * time.Second); !processalive.Exited(host.PID); {
		if time.Now().After(deadline) {
			t.Fatal("chat host did not exit")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestRemovingAProjectWhoseChatHostWasKilled(t *testing.T) {
	ctx := context.Background()
	st := sqlitetest.MustOpen(t)
	hosts := t.TempDir()
	projects := projectsvc.NewWithDeps(projectsvc.Deps{Store: st, Sessions: newServiceOverChatHosts(t, st, hosts)})
	_, project, recs := addProjectWithSessions(t, st, projects)
	killRealChatHost(t, hosts, recs[1].ID)

	if _, err := projects.Remove(ctx, project.ID); err != nil {
		t.Fatal(err)
	}
	for _, rec := range recs {
		if got, _, err := st.GetSession(ctx, rec.ID); err != nil || !got.IsTerminated {
			t.Errorf("%s %s terminated = %v (%v), want ended", rec.Kind, rec.ID, got.IsTerminated, err)
		}
	}
	if row, _, err := st.GetProject(ctx, string(project.ID)); err != nil || row.ArchivedAt.IsZero() {
		t.Errorf("project archived = %v (%v), want removed", row.ArchivedAt, err)
	}
}

// launchRecorder launches a bare row; closing it goes through the real service.
type launchRecorder struct {
	*Service
	st       *sqlite.Store
	launched []domain.SessionID
}

func (l *launchRecorder) Spawn(ctx context.Context, cfg ports.SpawnConfig) (domain.Session, int, int, error) {
	now := time.Now()
	rec, _, err := l.st.CreateAutomationSession(ctx, domain.SessionRecord{
		ProjectID: cfg.ProjectID, Kind: cfg.Kind, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeChat,
		AutomationRunID: cfg.AutomationRunID, CreatedAt: now, UpdatedAt: now,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: now},
	})
	if err != nil {
		return domain.Session{}, 0, 0, err
	}
	l.launched = append(l.launched, rec.ID)
	return domain.Session{SessionRecord: rec}, 0, 0, nil
}

func (*launchRecorder) StoppedAgentMayRun(domain.SessionRecord) bool { return false }

// SendAutomationPrompt is never called: the automation does not continue a session.
func (*launchRecorder) SendAutomationPrompt(context.Context, domain.SessionID, string, string, string, string) error {
	return nil
}

func TestAutomationClosesAnOrchestratorWhoseChatHostWasKilled(t *testing.T) {
	ctx := context.Background()
	st := sqlitetest.MustOpen(t)
	if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "mer", Path: t.TempDir(), RegisteredAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	hosts := t.TempDir()
	spawner := &launchRecorder{Service: newServiceOverChatHosts(t, st, hosts), st: st}
	now := time.Date(2026, time.December, 23, 9, 0, 0, 0, time.UTC)
	scheduler := automation.New(automation.Deps{Store: st, Spawner: spawner, Clock: func() time.Time { return now }})
	if _, err := scheduler.Create(ctx, automation.CreateInput{
		ProjectID: "mer", DisplayName: "Daily plan", Prompt: "plan the day", Kind: domain.KindOrchestrator,
		RRule: "FREQ=DAILY", Timezone: "UTC",
	}); err != nil {
		t.Fatal(err)
	}
	tick := func(launched int) {
		t.Helper()
		if err := scheduler.Tick(ctx, now); err != nil {
			t.Fatal(err)
		}
		if len(spawner.launched) != launched {
			t.Fatalf("launched %v, want %d runs", spawner.launched, launched)
		}
	}
	now = now.Add(25 * time.Hour)
	tick(1)
	first := spawner.launched[0]
	killRealChatHost(t, hosts, first)
	rec, _, err := st.GetSession(ctx, first)
	if err != nil {
		t.Fatal(err)
	}
	rec.Activity.State = domain.ActivityExited
	if err := st.UpdateSession(ctx, rec); err != nil {
		t.Fatal(err)
	}

	now = now.Add(24 * time.Hour)
	tick(1) // The next occurrence is stored; the run still holds its slot.
	tick(2) // The crashed orchestrator is closed and the next run starts.
	tick(2)
	for i, ended := range []bool{true, false} {
		got, _, err := st.GetSession(ctx, spawner.launched[i])
		if err != nil || got.IsTerminated != ended {
			t.Errorf("run %d terminated = %v (%v), want %v", i+1, got.IsTerminated, err, ended)
		}
	}
}
