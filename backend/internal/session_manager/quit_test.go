package sessionmanager

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func TestStopAgentsForQuitPreservesResumableSession(t *testing.T) {
	for _, state := range []domain.ActivityState{domain.ActivityIdle, domain.ActivityExited} {
		t.Run(string(state), func(t *testing.T) {
			manager, store, runtime, workspace := newManager()
			store.sessions["mer-1"] = domain.SessionRecord{
				ID: "mer-1", ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessCodex,
				Activity: domain.Activity{State: state},
				Metadata: domain.SessionMetadata{
					WorkspacePath: "/ws/mer-1", Branch: "ao/mer-1", RuntimeHandleID: "pane-mer-1",
					RuntimeLaunchID: "launch-current", AgentSessionID: "native-thread-1",
				},
			}
			runtime.aliveByHandle = map[string]bool{"pane-mer-1": true}
			shells := &fakeShellTerminalCloser{}
			manager.SetShellTerminalCloser(shells)
			if err := manager.StopAgentsForQuit(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(shells.began) != 0 || len(shells.suspended) != 1 || len(shells.ended) != 1 {
				t.Fatalf("quit must keep the session's shells to restore: began=%v suspended=%v released=%v",
					shells.began, shells.suspended, shells.ended)
			}
			got := store.sessions["mer-1"]
			if runtime.destroyed != 1 || got.IsTerminated || got.Activity.State != domain.ActivityExited {
				t.Fatalf("destroyed=%d, session=%+v", runtime.destroyed, got)
			}
			if got.Metadata.WorkspacePath != "/ws/mer-1" || got.Metadata.Branch != "ao/mer-1" ||
				got.Metadata.AgentSessionID != "native-thread-1" || got.Metadata.RuntimeReleasedLaunchID != "launch-current" {
				t.Fatalf("resumable identity changed: %+v", got.Metadata)
			}
			if workspace.destroyed != 0 {
				t.Fatal("desktop quit removed a worktree")
			}
		})
	}
}

func TestStopAgentsForQuitPreservesUpdatedAt(t *testing.T) {
	before := time.Date(2026, 8, 2, 11, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		rec  domain.SessionRecord
	}{
		{
			name: "tui",
			rec: domain.SessionRecord{
				ID: "mer-tui", ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessCodex, Mode: domain.SessionModeTUI,
				Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: before}, UpdatedAt: before,
				Metadata: domain.SessionMetadata{WorkspacePath: "/ws/mer-tui", Branch: "ao/mer-tui", RuntimeHandleID: "pane-mer-tui", RuntimeLaunchID: "launch-1"},
			},
		},
		{
			name: "chat",
			rec: domain.SessionRecord{
				ID: "mer-chat", ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
				Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: before}, UpdatedAt: before,
				Metadata: domain.SessionMetadata{WorkspacePath: "/ws/mer-chat", Branch: "ao/mer-chat", ProviderConversationID: "conv-1", ControllerGeneration: "gen-1"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newFakeStore()
			st.projects["mer"] = domain.ProjectRecord{ID: "mer", Config: testRoleAgents()}
			st.sessions[tc.rec.ID] = tc.rec
			rt := &fakeRuntime{aliveByHandle: map[string]bool{"pane-mer-tui": true}}
			chat := &recordingLauncher{}
			var got ports.ActivitySignal
			var recorded bool
			lcm := &contendedActivityLCM{
				fakeLCM: &fakeLCM{store: st},
				before: func(_ int, id domain.SessionID, signal ports.ActivitySignal) {
					if id == tc.rec.ID {
						got = signal
						recorded = true
					}
				},
			}
			manager := New(Deps{
				Runtime: rt, Agents: fakeAgents{}, Workspace: &fakeWorkspace{}, Store: st,
				Messenger: &fakeMessenger{}, Lifecycle: lcm, Chat: chat,
				LookPath: func(string) (string, error) { return "/bin/true", nil },
			})
			if err := manager.StopAgentsForQuit(context.Background()); err != nil {
				t.Fatal(err)
			}
			if !recorded {
				t.Fatalf("%s: expected exited activity signal on quit", tc.rec.ID)
			}
			if got.State != domain.ActivityExited || !got.PreserveUpdatedAt {
				t.Fatalf("%s: signal = %+v, want ActivityExited with PreserveUpdatedAt", tc.rec.ID, got)
			}
		})
	}
}

func TestStopOrchestratorsForQuitSkipsWorkers(t *testing.T) {
	st := newFakeStore()
	st.projects["mer"] = domain.ProjectRecord{ID: "mer", Config: testRoleAgents()}
	st.sessions["mer-worker"] = domain.SessionRecord{
		ID: "mer-worker", ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
		Activity: domain.Activity{State: domain.ActivityActive},
		Metadata: domain.SessionMetadata{WorkspacePath: "/ws/mer-worker", Branch: "ao/mer-worker"},
	}
	st.sessions["mer-orch"] = domain.SessionRecord{
		ID: "mer-orch", ProjectID: "mer", Kind: domain.KindOrchestrator, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
		Activity: domain.Activity{State: domain.ActivityActive},
		Metadata: domain.SessionMetadata{WorkspacePath: "/ws/mer-orch", Branch: "ao/mer-orch"},
	}
	chat := &recordingLauncher{}
	manager := New(Deps{
		Runtime: &fakeRuntime{}, Agents: fakeAgents{}, Workspace: &fakeWorkspace{}, Store: st,
		Messenger: &fakeMessenger{}, Lifecycle: &fakeLCM{store: st}, Chat: chat,
		DataDir:  t.TempDir(),
		LookPath: func(string) (string, error) { return "/bin/true", nil },
	})
	if err := manager.StopOrchestratorsForQuit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st.sessions["mer-worker"].Activity.State != domain.ActivityActive {
		t.Fatalf("worker state = %q, want active", st.sessions["mer-worker"].Activity.State)
	}
	if st.sessions["mer-orch"].Activity.State != domain.ActivityExited {
		t.Fatalf("orchestrator state = %q, want exited", st.sessions["mer-orch"].Activity.State)
	}
	if _, err := os.Stat(manager.startAfterRestartPath("mer-orch")); err != nil {
		t.Fatalf("expected orchestrator start-after-restart marker: %v", err)
	}
	if _, err := os.Stat(manager.resumeAfterQuitPath("mer-orch")); err != nil {
		t.Fatalf("expected active orchestrator resume-after-quit marker: %v", err)
	}
	if _, err := os.Stat(manager.resumeAfterQuitPath("mer-worker")); !os.IsNotExist(err) {
		t.Fatalf("worker should not be marked resume-after-quit, err = %v", err)
	}
}

// The service log is the only sign that a process stayed behind, so it must
// name the one that hung: a hung reviewer once read as its worker (AO-805).
func TestStopNamesWhoDidNotStop(t *testing.T) {
	const (
		reviewer = "reviewer of session mer-1"
		worker   = "worker mer-1"
		hung     = " did not stop in time: its process may still be running, and if it is a chat it stays blocked until that process wakes or the computer restarts"
	)
	timeout := errors.Errorf("chat host: %w", context.DeadlineExceeded)
	refused := errors.New("host refused")
	cases := []struct {
		name                   string
		reviewerErr, workerErr error
		want, not              []string
	}{
		{"reviewer hangs", timeout, nil, []string{reviewer + hung}, []string{worker + hung}},
		{"worker hangs", nil, timeout, []string{worker + hung}, []string{reviewer}},
		{"both hang", timeout, timeout, []string{reviewer + hung, worker + hung}, nil},
		{"reviewer fails at once", refused, nil, []string{"stop " + reviewer + ": host refused"}, []string{hung}},
	}
	stops := map[string]func(*Manager, string) error{
		"quit": func(m *Manager, _ string) error { return m.StopAgentsForQuit(context.Background()) },
		"force stop": func(m *Manager, dataDir string) error {
			_, err := m.ForceStopWorkersForShutdown(context.Background(), dataDir, nil)
			return err
		},
	}
	for stopName, stop := range stops {
		for _, tc := range cases {
			t.Run(stopName+"/"+tc.name, func(t *testing.T) {
				st := newFakeStore()
				st.projects["mer"] = domain.ProjectRecord{ID: "mer", Config: testRoleAgents()}
				st.sessions["mer-1"] = domain.SessionRecord{
					ID: "mer-1", ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
					Activity: domain.Activity{State: domain.ActivityActive},
					Metadata: domain.SessionMetadata{WorkspacePath: "/ws/mer-1", Branch: "ao/mer-1"},
				}
				dataDir := t.TempDir()
				manager := New(Deps{
					Runtime: &fakeRuntime{}, Agents: fakeAgents{}, Workspace: &fakeWorkspace{}, Store: st,
					Messenger: &fakeMessenger{}, Lifecycle: &fakeLCM{store: st}, Chat: &recordingLauncher{stopErr: tc.workerErr},
					DataDir:  dataDir,
					LookPath: func(string) (string, error) { return "/bin/true", nil },
				})
				manager.SetReviewerTerminator(&fakeReviewerTerminator{teardownErr: tc.reviewerErr})

				err := stop(manager, dataDir)
				if err == nil {
					t.Fatal("a failed stop was not reported")
				}
				for _, want := range tc.want {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error does not say %q:\n%v", want, err)
					}
				}
				for _, not := range tc.not {
					if strings.Contains(err.Error(), not) {
						t.Errorf("error wrongly says %q:\n%v", not, err)
					}
				}
			})
		}
	}
}
