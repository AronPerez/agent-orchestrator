package sessionmanager

import (
	"context"
	"log/slog"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/runtime/runtimeselect"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// rootedRuntime is a fake runtime that names the roots of its terminals.
type rootedRuntime struct{ *fakeRuntime }

func (rootedRuntime) BoundedProcessRoots(_ context.Context, handle ports.RuntimeHandle) ([]ports.ProcessRoot, error) {
	if handle.ID != "h1" {
		return nil, errors.New("another terminal")
	}
	return []ports.ProcessRoot{{PID: 41}}, nil
}

// terminalLab is a manager with one terminal session, whose list of what was
// started, runtime stop and folder removal are recorded in order.
func terminalLab(t *testing.T, kind domain.SessionKind, destroyErr error) (*Manager, *fakeStore, *[]string) {
	t.Helper()
	events := &[]string{}
	m, st, rt, ws := newManager()
	rt.destroyErr = destroyErr
	rt.onDestroy = func(int, ports.RuntimeHandle) { *events = append(*events, "destroy") }
	ws.destroyHook = func() { *events = append(*events, "remove folder") }
	m.runtime, m.dataDir = rootedRuntime{rt}, t.TempDir()
	m.listChatStarted = recordedList(events)
	m.listTerminalStarted = func(ctx context.Context, session persistenthost.ArchivedChat, rootsOf func(context.Context) ([]ports.ProcessRoot, error)) (func(context.Context) ([]persistenthost.Program, error), []persistenthost.Program, error) {
		roots, err := rootsOf(ctx)
		if err != nil {
			t.Error(err)
		}
		if session.SessionID != "mer-1" || session.Folder != "/ws/mer-1" || !slices.Equal(roots, []ports.ProcessRoot{{PID: 41}}) {
			t.Errorf("listed %+v below %v, want mer-1 in its folder below its terminal", session, roots)
		}
		return recordedList(events)(context.Background(), session)
	}
	project := st.projects["mer"]
	project.Path = "/repo"
	st.projects["mer"] = project
	st.sessions["mer-1"] = domain.SessionRecord{
		ID: "mer-1", ProjectID: "mer", Kind: kind, Mode: domain.SessionModeTUI,
		Activity: domain.Activity{State: domain.ActivityActive},
		Metadata: domain.SessionMetadata{WorkspacePath: "/ws/mer-1", RuntimeHandleID: "h1"},
	}
	return m, st, events
}

func TestArchiveEndsWhatATerminalStartedAfterItsRuntimeStops(t *testing.T) {
	ctx := context.Background()
	for name, archive := range map[string]func(*Manager) error{
		"at once":               func(m *Manager) error { _, err := m.Kill(ctx, "mer-1"); return err },
		"cleanup in background": func(m *Manager) error { _, err := m.RequestKill(ctx, "mer-1"); return err },
	} {
		for _, kind := range []domain.SessionKind{domain.KindWorker, domain.KindOrchestrator} {
			t.Run(string(kind)+" "+name, func(t *testing.T) {
				m, _, events := terminalLab(t, kind, nil)
				if err := archive(m); err != nil {
					t.Fatal(err)
				}
				if want := []string{"list", "destroy", "end", "remove folder"}; !slices.Equal(*events, want) {
					t.Fatalf("events = %v, want %v", *events, want)
				}
			})
		}
	}
}

func TestArchiveEndsNothingWhenTheTerminalIsNotDestroyed(t *testing.T) {
	for _, kind := range []domain.SessionKind{domain.KindWorker, domain.KindOrchestrator} {
		t.Run(string(kind), func(t *testing.T) {
			m, _, events := terminalLab(t, kind, errors.New("the terminal did not stop"))
			if _, err := m.Kill(context.Background(), "mer-1"); err == nil {
				t.Fatal("archive succeeded, want it refused")
			}
			if slices.Contains(*events, "end") {
				t.Fatalf("events = %v, want nothing ended", *events)
			}
		})
	}
}

func TestOtherEndsOfATerminalLeaveWhatItStarted(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		kind domain.SessionKind
		stop func(*Manager) error
	}{
		"a move or transfer": {domain.KindWorker, func(m *Manager) error {
			_, err := m.Kill(KeepStartedPrograms(ctx), "mer-1")
			return err
		}},
		"orchestrator replacement": {domain.KindOrchestrator, func(m *Manager) error {
			return m.RetireForReplacement(ctx, "mer-1")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			m, _, events := terminalLab(t, tc.kind, nil)
			if err := tc.stop(m); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(*events, "destroy") || slices.Contains(*events, "list") {
				t.Fatalf("events = %v, want a stop and no list", *events)
			}
		})
	}
}

// A chat session is listed as before, whatever its handle says.
func TestArchiveOfAChatListsNoTerminal(t *testing.T) {
	m, _, events := startedLab(t, domain.KindWorker, nil)
	m.listTerminalStarted = func(context.Context, persistenthost.ArchivedChat, func(context.Context) ([]ports.ProcessRoot, error)) (func(context.Context) ([]persistenthost.Program, error), []persistenthost.Program, error) {
		t.Error("listed a terminal for a chat session")
		return func(context.Context) ([]persistenthost.Program, error) { return nil, nil }, nil, nil
	}
	if _, err := m.Kill(context.Background(), "mer-1"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"list", "stop", "end", "remove folder"}; !slices.Equal(*events, want) {
		t.Fatalf("events = %v, want %v", *events, want)
	}
}

// On Linux the runtime ends a terminal's programs itself. The runtime the
// service wires must name its roots, or a Mac would look for nothing below them.
func TestTerminalProgramsAreListedOnAMacOnly(t *testing.T) {
	m := New(Deps{Logger: slog.Default()})
	if got, want := m.listTerminalStarted != nil, runtime.GOOS == "darwin"; got != want {
		t.Fatalf("lists terminal programs = %t on %s, want %t", got, runtime.GOOS, want)
	}
	selected := runtimeselect.New(slog.Default(), filepath.Join(t.TempDir(), "running.json"))
	if _, ok := selected.(ports.RuntimeProcessRootBoundInspector); !ok && runtime.GOOS == "darwin" {
		t.Fatalf("the runtime %T does not name its process roots", selected)
	}
}
