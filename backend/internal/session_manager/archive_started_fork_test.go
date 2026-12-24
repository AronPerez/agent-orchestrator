package sessionmanager

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

type stopEventLauncher struct {
	*recordingLauncher
	events *[]string
}

func (l stopEventLauncher) StopChat(ctx context.Context, id domain.SessionID) error {
	*l.events = append(*l.events, "stop")
	return l.recordingLauncher.StopChat(ctx, id)
}

type listStartedFunc = func(context.Context, persistenthost.ArchivedChat) (func(context.Context) ([]persistenthost.Program, error), []persistenthost.Program, error)

func recordedList(events *[]string) listStartedFunc {
	return func(context.Context, persistenthost.ArchivedChat) (func(context.Context) ([]persistenthost.Program, error), []persistenthost.Program, error) {
		*events = append(*events, "list")
		return func(context.Context) ([]persistenthost.Program, error) {
			*events = append(*events, "end")
			return []persistenthost.Program{{PID: 7, Name: "node"}}, nil
		}, nil, nil
	}
}

// startedLab is a chat manager whose list of what an agent started, stops and
// folder removals are recorded in order.
func startedLab(t *testing.T, kind domain.SessionKind, stopErr error) (*Manager, *fakeStore, *[]string) {
	t.Helper()
	events := &[]string{}
	m, st, _ := newChatManager(t, stopEventLauncher{&recordingLauncher{stopErr: stopErr}, events})
	m.workspace.(*fakeWorkspace).destroyHook = func() { *events = append(*events, "remove folder") }
	m.forceEndChat = func(context.Context, string, string) error { return errors.New("refused") }
	m.listChatStarted = recordedList(events)
	project := st.projects["mer"]
	project.Path = "/repo"
	st.projects["mer"] = project
	st.sessions["mer-1"] = domain.SessionRecord{
		ID: "mer-1", ProjectID: "mer", Kind: kind, Mode: domain.SessionModeChat,
		Metadata: domain.SessionMetadata{Branch: "ao/mer-1/root", WorkspacePath: "/ws/mer-1"},
	}
	return m, st, events
}

func TestArchiveEndsWhatTheAgentStartedBeforeTheFolderGoes(t *testing.T) {
	ctx := context.Background()
	for name, archive := range map[string]func(*Manager) error{
		"at once":               func(m *Manager) error { _, err := m.Kill(ctx, "mer-1"); return err },
		"cleanup in background": func(m *Manager) error { _, err := m.RequestKill(ctx, "mer-1"); return err },
	} {
		for _, kind := range []domain.SessionKind{domain.KindWorker, domain.KindOrchestrator} {
			t.Run(string(kind)+" "+name, func(t *testing.T) {
				m, _, events := startedLab(t, kind, nil)
				if err := archive(m); err != nil {
					t.Fatal(err)
				}
				if want := []string{"list", "stop", "end", "remove folder"}; !slices.Equal(*events, want) {
					t.Fatalf("events = %v, want %v", *events, want)
				}
			})
		}
	}

	// A record that already ended takes the other stop.
	t.Run("an ended record", func(t *testing.T) {
		m, st, events := startedLab(t, domain.KindWorker, nil)
		rec := st.sessions["mer-1"]
		rec.IsTerminated = true
		st.sessions["mer-1"] = rec
		if _, err := m.Kill(ctx, "mer-1"); err != nil {
			t.Fatal(err)
		}
		if want := []string{"list", "stop", "end", "remove folder"}; !slices.Equal(*events, want) {
			t.Fatalf("events = %v, want %v", *events, want)
		}
	})
}

func TestArchiveSignalsNothingWhenTheStopIsNotConfirmed(t *testing.T) {
	for name, terminated := range map[string]bool{"live": false, "ended record": true} {
		t.Run(name, func(t *testing.T) {
			m, st, events := startedLab(t, domain.KindWorker, errors.New("chat host did not answer"))
			rec := st.sessions["mer-1"]
			rec.IsTerminated = terminated
			st.sessions["mer-1"] = rec
			_, err := m.Kill(context.Background(), "mer-1")
			if !terminated && !errors.Is(err, ErrWorkerStopUnconfirmed) {
				t.Fatalf("archive = %v, want the stop refused", err)
			}
			if slices.Contains(*events, "end") {
				t.Fatalf("events = %v, want nothing ended", *events)
			}
		})
	}
}

func TestExitQuitAndReplacementLeaveWhatTheAgentStarted(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		kind domain.SessionKind
		stop func(*Manager) error
	}{
		"exit, as a restart does": {domain.KindWorker, func(m *Manager) error {
			_, err := m.ExitAgent(ctx, "mer-1")
			return err
		}},
		"app quit": {domain.KindWorker, func(m *Manager) error { return m.StopAgentsForQuit(ctx) }},
		"orchestrator replacement": {domain.KindOrchestrator, func(m *Manager) error {
			return m.RetireForReplacement(ctx, "mer-1")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			m, _, events := startedLab(t, tc.kind, nil)
			if err := tc.stop(m); err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(*events, "stop") || slices.Contains(*events, "list") {
				t.Fatalf("events = %v, want a stop and no list", *events)
			}
		})
	}
}

// Best effort: the archive never fails for a program that stays.
func TestArchiveSucceedsWhenWhatTheAgentStartedCannotBeEnded(t *testing.T) {
	m, st, _ := startedLab(t, domain.KindWorker, nil)
	m.listChatStarted = func(context.Context, persistenthost.ArchivedChat) (func(context.Context) ([]persistenthost.Program, error), []persistenthost.Program, error) {
		return func(context.Context) ([]persistenthost.Program, error) {
			return nil, errors.New("processes not confirmed gone: [7]")
		}, []persistenthost.Program{{PID: 8, Name: "node"}}, errors.New("could not look for all of it")
	}
	if _, err := m.Kill(context.Background(), "mer-1"); err != nil {
		t.Fatal(err)
	}
	if !st.sessions["mer-1"].IsTerminated || m.workspace.(*fakeWorkspace).destroyed != 1 {
		t.Fatal("want the session archived and its folder removed")
	}
}

// Only a folder the session has to itself proves where a program without a
// parent came from.
func TestArchiveLooksOnlyInTheSessionsOwnFolder(t *testing.T) {
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for name, tc := range map[string]struct{ workspace, project, want string }{
		"its own worktree":             {"/ws/mer-1", "/repo", "/ws/mer-1"},
		"the project folder":           {"/repo", "/repo", ""},
		"a folder holding it":          {"/code", "/code/repo", ""},
		"no folder, as a subagent":     {"", "/repo", ""},
		"a project with no known path": {"/ws/mer-1", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			m, st, _ := startedLab(t, domain.KindWorker, nil)
			project := st.projects["mer"]
			project.Path = tc.project
			st.projects["mer"] = project
			rec := st.sessions["mer-1"]
			rec.Metadata.WorkspacePath, rec.CreatedAt = tc.workspace, created
			st.sessions["mer-1"] = rec
			var asked []persistenthost.ArchivedChat
			m.listChatStarted = func(_ context.Context, chat persistenthost.ArchivedChat) (func(context.Context) ([]persistenthost.Program, error), []persistenthost.Program, error) {
				asked = append(asked, chat)
				return func(context.Context) ([]persistenthost.Program, error) { return nil, nil }, nil, nil
			}
			if _, err := m.Kill(context.Background(), "mer-1"); err != nil {
				t.Fatal(err)
			}
			want := []persistenthost.ArchivedChat{{DataDir: m.dataDir, SessionID: "mer-1", Created: created, Folder: tc.want}}
			if !slices.Equal(asked, want) {
				t.Fatalf("asked = %+v, want %+v", asked, want)
			}
		})
	}
}

func TestMoveAndReplacementLeaveWhatTheAgentStarted(t *testing.T) {
	ctx := context.Background()

	t.Run("a replaced orchestrator's subagent", func(t *testing.T) {
		m, st, events := startedLab(t, domain.KindOrchestrator, nil)
		st.sessions["mer-2"] = domain.SessionRecord{
			ID: "mer-2", ProjectID: "mer", Kind: domain.KindSubagent, Mode: domain.SessionModeChat,
			ParentSessionID: "mer-1",
		}
		if err := m.RetireForReplacement(ctx, "mer-1"); err != nil {
			t.Fatal(err)
		}
		if !st.sessions["mer-2"].IsTerminated || slices.Contains(*events, "list") {
			t.Fatalf("subagent ended = %t, events = %v; want it ended with no list", st.sessions["mer-2"].IsTerminated, *events)
		}
	})

	t.Run("an unfinished arrival ended on this computer", func(t *testing.T) {
		m, st, events := startedLab(t, domain.KindWorker, nil)
		transfer := domain.SessionTransfer{TransferID: "t1"}
		rec := st.sessions["mer-1"]
		rec.ClientRequestID, rec.ClientRequestHash = "transfer-t1", transferRequestHash(transfer)
		st.sessions["mer-1"] = rec
		if _, _, err := m.receivedSession(ctx, transfer); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(*events, "stop") || slices.Contains(*events, "list") {
			t.Fatalf("events = %v, want a stop and no list", *events)
		}
	})

	t.Run("a session committed to another computer", func(t *testing.T) {
		st := sqlitetest.MustOpenAt(t, t.TempDir())
		if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "mer", Path: "/repo", Config: testRoleAgents()}); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		rec, err := st.CreateSession(ctx, domain.SessionRecord{
			ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeChat,
			Activity: domain.Activity{State: domain.ActivityIdle}, CreatedAt: now, UpdatedAt: now,
			Metadata: domain.SessionMetadata{Branch: "ao/mer-1/root", WorkspacePath: "/ws/mer-1"},
		})
		if err != nil {
			t.Fatal(err)
		}
		events := &[]string{}
		m := New(Deps{
			Runtime: &fakeRuntime{}, Agents: fakeAgents{}, Workspace: &fakeWorkspace{}, Store: st,
			Messenger: &fakeMessenger{}, Lifecycle: lifecycle.New(st, nil), DataDir: t.TempDir(),
			Chat:     stopEventLauncher{&recordingLauncher{}, events},
			LookPath: func(string) (string, error) { return "/bin/true", nil },
		})
		m.listChatStarted = recordedList(events)
		if err := st.RecordPendingTransfer(ctx, rec.ID, domain.SessionMovedTo{TransferID: "started-transfer", HostID: "h", ProjectID: "p"}, now); err != nil {
			t.Fatal(err)
		}
		if _, err := m.CommitTransfer(ctx, rec.ID, "started-transfer", domain.SessionTransferDestination{HostID: "h", ProjectID: "p", SessionID: "s"}); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(*events, "stop") || slices.Contains(*events, "list") {
			t.Fatalf("events = %v, want a stop and no list", *events)
		}
	})
}
