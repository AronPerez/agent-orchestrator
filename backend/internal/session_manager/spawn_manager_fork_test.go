package sessionmanager

import (
	"context"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// newSpawnManagerFixture has a running orchestrator and two workers, mer-2 and mer-4.
func newSpawnManagerFixture(t *testing.T, mode domain.OrchestratorMode) (*Manager, *fakeStore, *recordingLauncher) {
	t.Helper()
	launcher := &recordingLauncher{}
	m, st, _ := newChatManager(t, statefulLauncher{launcher})
	m.runBackground = func(work func()) { work() }
	seedV2Orchestrator(st, domain.ActivityIdle)
	m.SetOrchestratorMode(modeSetting(&mode))
	for _, id := range []domain.SessionID{"mer-2", "mer-4"} {
		st.sessions[id] = domain.SessionRecord{ID: id, ProjectID: chatTestProject, Kind: domain.KindWorker}
	}
	st.num = 10
	return m, st, launcher
}

func TestAStartedWorkerIsToldTheManagerItWasStartedFor(t *testing.T) {
	for _, mode := range []domain.OrchestratorMode{domain.OrchestratorModeV1, domain.OrchestratorModeV2} {
		for name, tc := range map[string]struct {
			starter      domain.SessionID
			prepared     bool
			earlyManager domain.SessionID
			agents       int
		}{
			"started by a session":                         {starter: "mer-2", agents: 1},
			"started by a person":                          {agents: 1},
			"agent started early, before the manager":      {prepared: true, agents: 2},
			"agent started early, for another manager":     {prepared: true, earlyManager: "mer-2", agents: 2},
			"agent started early, already for the manager": {prepared: true, earlyManager: "mer-4", agents: 1},
		} {
			m, st, launcher := newSpawnManagerFixture(t, mode)
			cfg := asyncChatSpawnConfig("do the thing")
			cfg.ParentSessionID, cfg.ManagerSessionID = tc.starter, "mer-4"
			if tc.starter == "" {
				cfg.CreatedBy = domain.SessionCreatedByUser
			}
			if tc.prepared {
				token, err := m.PrepareTaskWorkspace(context.Background(), st.projects[string(chatTestProject)])
				if err != nil {
					t.Fatal(err)
				}
				early := asyncChatSpawnConfig("")
				early.CreatedBy, early.ManagerSessionID = domain.SessionCreatedByUser, tc.earlyManager
				m.StartTaskAgent(token, early)
				cfg.TaskPreparation = token
			}
			rec, _, _, err := m.Spawn(context.Background(), cfg)
			if err != nil {
				t.Fatalf("%s, %s: %v", mode, name, err)
			}
			if got := st.sessions[rec.ID]; got.ManagerSessionID != "mer-4" || got.ParentSessionID != tc.starter {
				t.Errorf("%s, %s: stored manager %q, starter %q", mode, name, got.ManagerSessionID, got.ParentSessionID)
			}
			if len(launcher.started) != tc.agents {
				t.Errorf("%s, %s: %d agents started, want %d", mode, name, len(launcher.started), tc.agents)
			}
			told := launcher.started[len(launcher.started)-1].SystemPrompt
			if !strings.Contains(told, "Report meaningful progress to your manager (`mer-4`):") || strings.Contains(told, "started you") {
				t.Errorf("%s, %s: first instructions do not name the manager:\n%s", mode, name, told)
			}
		}
	}
}

func TestNamingTheStarterAsManagerStoresNothing(t *testing.T) {
	m, st, _ := newSpawnManagerFixture(t, domain.OrchestratorModeV2)
	cfg := asyncChatSpawnConfig("do the thing")
	cfg.ParentSessionID, cfg.ManagerSessionID = "mer-2", "mer-2"
	rec, _, _, err := m.Spawn(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.sessions[rec.ID]; got.ManagerSessionID != "" || got.ParentSessionID != "mer-2" {
		t.Errorf("stored manager %q, starter %q", got.ManagerSessionID, got.ParentSessionID)
	}
}

func TestOnlyWorkersStartUnderANamedManager(t *testing.T) {
	m, st, launcher := newSpawnManagerFixture(t, domain.OrchestratorModeV2)
	before := len(st.sessions)
	for _, cfg := range []ports.SpawnConfig{
		{Kind: domain.KindOrchestrator},
		{Kind: domain.KindSubagent, ParentSessionID: "mer-2"},
		{Kind: domain.KindWorker, RequestedOutput: domain.RequestedOutputRoutine},
	} {
		cfg.ProjectID, cfg.Harness, cfg.ManagerSessionID = chatTestProject, domain.HarnessCodex, "mer-4"
		_, _, _, err := m.Spawn(context.Background(), cfg)
		var refused *domain.ManagerChangeRefusedError
		if !errors.As(err, &refused) || refused.Reason != domain.ManagerRefusedNotWorker {
			t.Errorf("%s %s: err = %v", cfg.Kind, cfg.RequestedOutput, err)
		}
	}
	if len(st.sessions) != before || len(launcher.started) != 0 {
		t.Errorf("refused starts left %d sessions, want %d, and %d agents", len(st.sessions), before, len(launcher.started))
	}
}

func TestARetriedStartKeepsItsManager(t *testing.T) {
	m, st, launcher := newSpawnManagerFixture(t, domain.OrchestratorModeV2)
	launcher.startErr = errors.New("not signed in")
	cfg := asyncChatSpawnConfig("do the thing")
	cfg.ParentSessionID, cfg.ManagerSessionID = "mer-2", "mer-4"
	rec, _, _, err := m.Spawn(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.sessions[rec.ID]; got.ProvisionState != domain.SessionProvisionFailed || got.ManagerSessionID != "mer-4" {
		t.Fatalf("failed start = %s, manager %q", got.ProvisionState, got.ManagerSessionID)
	}
	launcher.startErr = nil
	if _, err := m.ResumeAgentWithMode(context.Background(), rec.ID); err != nil {
		t.Fatal(err)
	}
	told := launcher.started[len(launcher.started)-1].SystemPrompt
	if got := st.sessions[rec.ID]; got.ManagerSessionID != "mer-4" || !strings.Contains(told, "your manager (`mer-4`)") {
		t.Errorf("after the retry: manager %q, instructions:\n%s", got.ManagerSessionID, told)
	}
}

// The manager gets reports only: what a worker may do is limited by its starter.
func TestAManagersPermissionsAreNeverUsed(t *testing.T) {
	for name, tc := range map[string]struct{ starter, manager domain.PermissionMode }{
		"the starter has fewer rights": {domain.PermissionModeAcceptEdits, domain.PermissionModeBypassPermissions},
		"the starter has more rights":  {domain.PermissionModeBypassPermissions, domain.PermissionModeAcceptEdits},
	} {
		stored := map[domain.SessionID]domain.PermissionMode{}
		for _, manager := range []domain.SessionID{"", "mer-4"} {
			m, st, _ := newSpawnManagerFixture(t, domain.OrchestratorModeV2)
			for id, mode := range map[domain.SessionID]domain.PermissionMode{"mer-2": tc.starter, "mer-4": tc.manager} {
				rec := st.sessions[id]
				rec.Harness, rec.Mode, rec.Metadata.Permissions = domain.HarnessCodex, domain.SessionModeChat, mode
				st.sessions[id] = rec
			}
			cfg := asyncChatSpawnConfig("do the thing")
			cfg.ParentSessionID, cfg.ManagerSessionID = "mer-2", manager
			rec, _, _, err := m.Spawn(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			stored[manager] = st.sessions[rec.ID].Metadata.Permissions
			cfg.AgentConfig.Permissions = domain.PermissionModeBypassPermissions
			_, _, _, err = m.Spawn(context.Background(), cfg)
			if allowed := tc.starter == domain.PermissionModeBypassPermissions; (err == nil) != allowed {
				t.Errorf("%s, manager %q: asking for bypass = %v, want allowed %v", name, manager, err, allowed)
			}
		}
		if stored[""] != stored["mer-4"] {
			t.Errorf("%s: permissions %q with a manager, %q without", name, stored["mer-4"], stored[""])
		}
	}
}

type managerClosesStore struct{ *fakeStore }

func (managerClosesStore) CreateSession(context.Context, domain.SessionRecord) (domain.SessionRecord, error) {
	return domain.SessionRecord{}, managerClosed()
}

func managerClosed() error {
	return &domain.ManagerChangeRefusedError{Reason: domain.ManagerRefusedClosed, Session: "mer-4"}
}

// The write that stores the session has the last word: refused there, nothing may be left of the start.
func TestAManagerThatClosesDuringTheStartStartsNothing(t *testing.T) {
	m, st, launcher := newSpawnManagerFixture(t, domain.OrchestratorModeV2)
	before := len(st.sessions)
	m.store = managerClosesStore{st}
	cfg := asyncChatSpawnConfig("do the thing")
	cfg.CreatedBy, cfg.ManagerSessionID = domain.SessionCreatedByUser, "mer-4"
	_, _, _, err := m.Spawn(context.Background(), cfg)
	var refused *domain.ManagerChangeRefusedError
	if !errors.As(err, &refused) || refused.Reason != domain.ManagerRefusedClosed {
		t.Errorf("err = %v", err)
	}
	if len(st.sessions) != before || len(launcher.started) != 0 {
		t.Errorf("%d sessions, want %d; %d agents", len(st.sessions), before, len(launcher.started))
	}
}

// The person picks another manager and sends again: the page keeps its worktree, files and agent.
func TestARefusedSendKeepsThePreparedTask(t *testing.T) {
	for next, agents := range map[domain.SessionID]int{"mer-4": 1, "mer-2": 2} {
		m, st, launcher := newSpawnManagerFixture(t, domain.OrchestratorModeV2)
		token, err := m.PrepareTaskWorkspace(context.Background(), st.projects[string(chatTestProject)])
		if err != nil {
			t.Fatal(err)
		}
		early := asyncChatSpawnConfig("")
		early.CreatedBy, early.ManagerSessionID = domain.SessionCreatedByUser, "mer-4"
		m.StartTaskAgent(token, early)
		before := len(st.sessions)

		cfg := asyncChatSpawnConfig("do the thing")
		cfg.CreatedBy, cfg.ManagerSessionID, cfg.TaskPreparation = domain.SessionCreatedByUser, "mer-4", token
		st.promoteTaskErr = managerClosed()
		_, _, _, err = m.Spawn(context.Background(), cfg)
		var refused *domain.ManagerChangeRefusedError
		if !errors.As(err, &refused) || refused.Reason != domain.ManagerRefusedClosed {
			t.Fatalf("err = %v", err)
		}
		if prepared := st.sessions[domain.SessionID(token)]; !prepared.IsTaskPreparation || len(st.sessions) != before || !launcher.live || len(launcher.queued) != 0 {
			t.Errorf("after the refusal: prepared %v, %d sessions, want %d; agent live %v; %d prompts", prepared.IsTaskPreparation, len(st.sessions), before, launcher.live, len(launcher.queued))
		}

		cfg.ManagerSessionID, st.promoteTaskErr = next, nil
		rec, _, _, err := m.Spawn(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		if rec.ID != domain.SessionID(token) || st.sessions[rec.ID].ManagerSessionID != next || len(launcher.started) != agents {
			t.Errorf("sent again for %s: session %s, want %s; manager %q; %d agents, want %d", next, rec.ID, token, st.sessions[rec.ID].ManagerSessionID, len(launcher.started), agents)
		}
	}
}

// A starter on another computer has an id of that computer. Here, the same id is some other session.
func TestAStarterOnAnotherComputerIsNotTheManager(t *testing.T) {
	for manager, allowed := range map[domain.SessionID]bool{"mer-4": false, "mer-2": true} {
		m, st, _ := newSpawnManagerFixture(t, domain.OrchestratorModeV2)
		before := len(st.sessions)
		cfg := asyncChatSpawnConfig("do the thing")
		cfg.ParentHostID, cfg.ParentSessionID, cfg.ManagerSessionID = "h_other", "mer-4", manager
		rec, _, _, err := m.Spawn(context.Background(), cfg)
		if allowed {
			if err != nil || st.sessions[rec.ID].ManagerSessionID != manager {
				t.Errorf("manager %s: stored %q, err %v", manager, st.sessions[rec.ID].ManagerSessionID, err)
			}
			continue
		}
		var refused *domain.ManagerChangeRefusedError
		if !errors.As(err, &refused) || refused.Reason != domain.ManagerRefusedElsewhere || refused.Session != manager || len(st.sessions) != before {
			t.Errorf("manager %s: err = %v, %d sessions, want %d", manager, err, len(st.sessions), before)
		}
	}
}
