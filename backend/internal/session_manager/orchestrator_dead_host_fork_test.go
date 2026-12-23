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
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
)

type realChatHost struct {
	t    *testing.T
	pid  int
	path string
}

// startRealChatHost runs a real chat host process for a session.
func startRealChatHost(t *testing.T, dataDir string, id domain.SessionID) realChatHost {
	t.Helper()
	transport, err := persistenthost.ConnectOrStart(context.Background(), persistenthost.Config{
		SessionID: string(id), DataDir: dataDir, Workdir: t.TempDir(), Env: os.Environ(), Argv: []string{"/bin/cat"},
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
	for name, tc := range map[string]struct{ daemonRestarted, archive bool }{
		"restart":                        {},
		"restart after a daemon restart": {daemonRestarted: true},
		"archive":                        {archive: true},
		"archive after a daemon restart": {daemonRestarted: true, archive: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			lab := newOrchestratorRestartLab(t)
			var logs bytes.Buffer
			lab.manager.logger = slog.New(slog.NewTextHandler(&logs, nil))
			host := startRealChatHost(t, lab.hosts, lab.first.ID)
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
				lab.requireTurn("archived", lab.queued, domain.TurnStateFailed, lab.first.ID, restartedTurnError)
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
