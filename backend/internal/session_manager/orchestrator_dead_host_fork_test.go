//go:build !windows

package sessionmanager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
)

type realChatHost struct {
	t    *testing.T
	pid  int
	path string
}

// startRealChatHost runs a real chat host for a session, with argv or an agent that ends with it.
func startRealChatHost(t *testing.T, dataDir string, id domain.SessionID, argv ...string) realChatHost {
	t.Helper()
	if len(argv) == 0 {
		argv = []string{"/bin/cat"}
	}
	transport, err := persistenthost.ConnectOrStart(context.Background(), persistenthost.Config{
		SessionID: string(id), DataDir: dataDir, Workdir: t.TempDir(), Env: os.Environ(), Argv: argv,
	})
	if err != nil {
		t.Fatal(err)
	}
	host := realChatHost{t: t, path: filepath.Join(dataDir, "chat-hosts", string(id), "host.json")}
	host.pid = int(host.descriptor()["pid"].(float64))
	t.Cleanup(func() {
		_ = transport.Stdin.Close()
		_ = syscall.Kill(host.pid, syscall.SIGCONT)
		_ = syscall.Kill(host.pid, syscall.SIGKILL)
	})
	return host
}

func (h realChatHost) descriptor() map[string]any {
	h.t.Helper()
	b, err := os.ReadFile(h.path)
	if err != nil {
		h.t.Fatal(err)
	}
	var descriptor map[string]any
	if err := json.Unmarshal(b, &descriptor); err != nil {
		h.t.Fatal(err)
	}
	return descriptor
}

func (h realChatHost) kill() {
	h.t.Helper()
	if err := syscall.Kill(h.pid, syscall.SIGKILL); err != nil {
		h.t.Fatal(err)
	}
	for deadline := time.Now().Add(15 * time.Second); !processalive.Exited(h.pid); {
		if time.Now().After(deadline) {
			h.t.Fatal("chat host did not exit")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// startStubbornChatHost's agent ignores its closed input, so it outlives a killed host.
func startStubbornChatHost(t *testing.T, dataDir string, id domain.SessionID, first string) (realChatHost, int) {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "agent.pid")
	host := startRealChatHost(t, dataDir, id, "/bin/sh", "-c", first+`echo $$ >"$1"; exec sleep 600`, "sh", pidFile)
	agent := 0
	for deadline := time.Now().Add(15 * time.Second); agent == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("agent did not start")
		}
		b, _ := os.ReadFile(pidFile) //nolint:gosec // Test-owned temporary path.
		agent, _ = strconv.Atoi(strings.TrimSpace(string(b)))
	}
	t.Cleanup(func() { _ = syscall.Kill(-agent, syscall.SIGKILL) })
	return host, agent
}

// watchedWorkspace runs touched before anything changes a worktree.
type watchedWorkspace struct {
	*fakeWorkspace
	touched func()
}

func (w watchedWorkspace) Destroy(ctx context.Context, info ports.WorkspaceInfo) error {
	w.touched()
	return w.fakeWorkspace.Destroy(ctx, info)
}

func (w watchedWorkspace) DestroyReclaim(ctx context.Context, info ports.WorkspaceInfo) (ports.WorkspaceReclaim, error) {
	w.touched()
	return w.fakeWorkspace.DestroyReclaim(ctx, info)
}

func (w watchedWorkspace) ForceDestroy(ctx context.Context, info ports.WorkspaceInfo) error {
	w.touched()
	return w.fakeWorkspace.ForceDestroy(ctx, info)
}

func (w watchedWorkspace) StashUncommitted(ctx context.Context, info ports.WorkspaceInfo) (string, error) {
	w.touched()
	return w.fakeWorkspace.StashUncommitted(ctx, info)
}

// restartDaemon gives the manager a chat service that holds no controller.
func (l *orchestratorRestartLab) restartDaemon() {
	l.chat = l.newChat()
	l.manager.chat = realQueueDrainLauncher{integrationChatLauncher{service: l.chat}}
}

// loseAttachment is what the daemon's controller sees when its host dies.
func (l *orchestratorRestartLab) loseAttachment() {
	agent := l.agents[0]
	agent.events <- ports.ChatEvent{
		Kind: ports.ChatEventControllerState, ControllerState: ports.ChatControllerStopped, Err: ports.ErrChatRecoveryInconclusive,
	}
	_ = agent.Close()
}

func TestOrchestratorWithAKilledChatHostCanBeRestartedOrArchived(t *testing.T) {
	for name, tc := range map[string]struct {
		daemonRestarted, archive, stubborn bool
		first                              string
	}{
		"restart":                                 {},
		"restart after a daemon restart":          {daemonRestarted: true},
		"archive":                                 {archive: true},
		"archive after a daemon restart":          {daemonRestarted: true, archive: true},
		"restart, agent ignores the closed input": {stubborn: true},
		"archive, agent ignores the closed input": {stubborn: true, archive: true},
		"restart, agent ignores SIGTERM too":      {stubborn: true, daemonRestarted: true, first: `trap '' TERM; `},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			lab := newOrchestratorRestartLab(t)
			var logs bytes.Buffer
			lab.manager.logger = slog.New(slog.NewTextHandler(&logs, nil))
			var host realChatHost
			agent := 0
			if tc.stubborn {
				host, agent = startStubbornChatHost(t, lab.hosts, lab.first.ID, tc.first)
			} else {
				host = startRealChatHost(t, lab.hosts, lab.first.ID)
			}
			touched := 0
			lab.manager.workspace = watchedWorkspace{lab.manager.workspace.(*fakeWorkspace), func() {
				touched++
				if agent != 0 && !processalive.Exited(agent) {
					t.Error("the worktree was touched while the agent was running")
				}
			}}
			host.kill()
			if tc.daemonRestarted {
				lab.restartDaemon()
			} else {
				lab.loseAttachment()
			}

			var sent []string
			if tc.archive {
				if _, err := lab.manager.RequestKill(ctx, lab.first.ID); err != nil {
					t.Fatalf("archive: %v", err)
				}
				lab.requireTurn("archived", lab.queued, domain.TurnStateFailed, lab.first.ID, domain.TurnErrorNeverDelivered)
			} else {
				if err := lab.manager.RetireForReplacement(ctx, lab.first.ID); err != nil {
					t.Fatalf("restart: %v", err)
				}
				sent = []string{"goal two"}
			}
			lab.requireTurn("stopped", lab.running, domain.TurnStateFailed, lab.first.ID, restartedTurnError)
			if want := fmt.Sprintf("hostPid=%d", host.pid); strings.Count(logs.String(), want) != 1 {
				t.Errorf("want one warning with %s, got:\n%s", want, logs.String())
			}

			if touched == 0 {
				t.Error("the worktree was never touched, so its order with the stop is unchecked")
			}
			if agent != 0 && !processalive.Exited(agent) {
				t.Error("the old agent is still running")
			}

			second := lab.spawn()
			if err := lab.chat.DrainQueued(ctx, second.ID); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, message := range lab.agents[len(lab.agents)-1].sent {
				got = append(got, message.Text)
			}
			if !slices.Equal(got, sent) {
				t.Errorf("new orchestrator was sent %q, want %q", got, sent)
			}
			recs, err := lab.store.ListSessions(ctx, chatTestProject)
			if err != nil {
				t.Fatal(err)
			}
			var live []domain.SessionID
			for _, rec := range recs {
				if rec.Kind == domain.KindOrchestrator && !rec.IsTerminated {
					live = append(live, rec.ID)
				}
			}
			if !slices.Equal(live, []domain.SessionID{second.ID}) {
				t.Errorf("live orchestrators = %v, want only %s", live, second.ID)
			}
		})
	}
}

// An earlier version could end an orchestrator and leave its chat host behind.
// Archiving it now keeps what waits, also when that host was killed.
func TestArchivingAnEndedOrchestratorWithAKilledChatHostKeepsTheQueue(t *testing.T) {
	ctx := context.Background()
	lab := newOrchestratorRestartLab(t)
	host := startRealChatHost(t, lab.hosts, lab.first.ID)
	host.kill()
	lab.restartDaemon()
	if err := lifecycle.New(lab.store, nil).MarkTerminated(ctx, lab.first.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := lab.manager.RequestKill(ctx, lab.first.ID); err != nil {
		t.Fatalf("archive: %v", err)
	}
	lab.requireTurn("ended one archived", lab.queued, domain.TurnStateQueued, lab.first.ID, "")
}

// A worker's stop result stays as it was; only its orphaned agent is now ended.
func TestArchivingAWorkerWithAKilledChatHostEndsItsOrphanedAgent(t *testing.T) {
	ctx := context.Background()
	lab := newOrchestratorRestartLab(t)
	worker, _, _, err := lab.manager.Spawn(ctx, ports.SpawnConfig{
		ProjectID: chatTestProject, Kind: domain.KindWorker, RequestedMode: domain.SessionModeChat, Async: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	host, agent := startStubbornChatHost(t, lab.hosts, worker.ID, "")
	host.kill()
	lab.restartDaemon()

	if _, err := lab.manager.RequestKill(ctx, worker.ID); err != nil {
		t.Fatalf("archive: %v", err)
	}
	if !processalive.Exited(agent) {
		t.Error("the orphaned agent is still running")
	}
	rec, _, err := lab.store.GetSession(ctx, worker.ID)
	if err != nil || !rec.IsTerminated {
		t.Errorf("worker terminated = %v (%v), want it archived", rec.IsTerminated, err)
	}
}

type secondFailureLauncher struct{ realQueueDrainLauncher }

func (l secondFailureLauncher) StopChat(ctx context.Context, id domain.SessionID) error {
	return errors.Join(l.realQueueDrainLauncher.StopChat(ctx, id), errors.New("disk full"))
}

func TestOrchestratorWhoseChatHostIsNotOnlyGoneStaysRefused(t *testing.T) {
	budget := retiredChatStopBudget
	retiredChatStopBudget = 500 * time.Millisecond
	t.Cleanup(func() { retiredChatStopBudget = budget })

	for name, breakIt := range map[string]func(*orchestratorRestartLab, realChatHost){
		"frozen host": func(_ *orchestratorRestartLab, host realChatHost) {
			if err := syscall.Kill(host.pid, syscall.SIGSTOP); err != nil {
				host.t.Fatal(err)
			}
		},
		"host that will not stop": func(_ *orchestratorRestartLab, host realChatHost) {
			descriptor := host.descriptor()
			descriptor["token"] = "not-its-token"
			b, err := json.Marshal(descriptor)
			if err == nil {
				err = os.WriteFile(host.path, b, 0o600)
			}
			if err != nil {
				host.t.Fatal(err)
			}
		},
		"killed host and a second failure": func(lab *orchestratorRestartLab, host realChatHost) {
			host.kill()
			lab.manager.chat = secondFailureLauncher{realQueueDrainLauncher{integrationChatLauncher{service: lab.chat}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			lab := newOrchestratorRestartLab(t)
			host := startRealChatHost(t, lab.hosts, lab.first.ID)
			lab.restartDaemon()
			breakIt(lab, host)
			lab.requireArchiveRefused()
			lab.requireRefused()
		})
	}
}
