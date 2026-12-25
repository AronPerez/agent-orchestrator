package sessionmanager

import (
	"errors"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// workerStartsManager is v2SpawnManager plus two workers of mer-0 and a subagent chain under one of them.
// mer-worker runs in Auto.
func workerStartsManager(t *testing.T, mode domain.OrchestratorMode) (*Manager, *fakeStore, *fakeRuntime) {
	t.Helper()
	m, st, rt := v2SpawnManager(t, mode)
	m.defaults = claudePermissionDefaults(domain.PermissionModeBypassPermissions)
	for id, rec := range map[domain.SessionID]domain.SessionRecord{
		"mer-worker": {Kind: domain.KindWorker, ParentSessionID: "mer-0"},
		"mer-other":  {Kind: domain.KindWorker, ParentSessionID: "mer-0"},
		"mer-sub":    {Kind: domain.KindSubagent, ParentSessionID: "mer-worker"},
		"mer-subsub": {Kind: domain.KindSubagent, ParentSessionID: "mer-sub"},
	} {
		rec.ID, rec.ProjectID, rec.Harness, rec.Mode = id, "mer", domain.HarnessClaudeCode, domain.SessionModeChat
		rec.Metadata.Permissions = domain.PermissionModeAuto
		st.sessions[id] = rec
		st.conversations[id] = domain.ConversationRecord{
			SessionID: id, Settings: domain.ConversationSettings{ApprovalMode: domain.PermissionModeAuto},
		}
	}
	return m, st, rt
}

func workerStart(parent domain.SessionID, permissions domain.PermissionMode) ports.SpawnConfig {
	return ports.SpawnConfig{ProjectID: "mer", Kind: domain.KindWorker, ParentSessionID: parent, Harness: domain.HarnessClaudeCode,
		AgentConfig: ports.AgentConfig{Permissions: permissions}}
}

func TestSpawn_AWorkerStartedByAV2WorkerReportsToIt(t *testing.T) {
	for _, from := range []domain.SessionID{"mer-worker", "mer-sub", "mer-subsub"} {
		for _, parent := range []domain.SessionID{"", "mer-worker", "mer-other", "mer-0", "mer-sub", "gone"} {
			m, _, rt := workerStartsManager(t, domain.OrchestratorModeV2)
			rec, _, _, err := m.Spawn(caller.With(ctx, string(from)), workerStart(parent, ""))
			if err != nil {
				t.Fatalf("from %s with parent %q: %v", from, parent, err)
			}
			if got := rt.lastCfg.Env[EnvPermissionMode]; rec.ParentSessionID != "mer-worker" || got != string(domain.PermissionModeAuto) {
				t.Errorf("from %s with parent %q: parent %q, permission %q; want the worker and its mode", from, parent, rec.ParentSessionID, got)
			}
			m, _, _ = workerStartsManager(t, domain.OrchestratorModeV2)
			_, _, _, err = m.Spawn(caller.With(ctx, string(from)), workerStart(parent, domain.PermissionModeBypassPermissions))
			if !errors.Is(err, ErrSpawnPermissionExceedsPolicy) {
				t.Errorf("from %s with parent %q: a looser mode than the worker's = %v, want refusal", from, parent, err)
			}
		}
	}
}

// A queued start has no caller: it names who queued it.
func TestSpawn_AQueuedStartFromAV2WorkersSubagentReportsToTheWorker(t *testing.T) {
	for _, queuedBy := range []domain.SessionID{"mer-worker", "mer-sub"} {
		m, _, _ := workerStartsManager(t, domain.OrchestratorModeV2)
		cfg := workerStart(queuedBy, "")
		cfg.RequireParentSession = true
		rec, _, _, err := m.Spawn(ctx, cfg)
		if err != nil || rec.ParentSessionID != "mer-worker" {
			t.Errorf("queued by %s: parent %q, %v; want the worker", queuedBy, rec.ParentSessionID, err)
		}
	}
}

func TestSpawn_V1AndSessionsWithNoOrchestratorKeepTheParentTheyName(t *testing.T) {
	for _, tc := range []struct {
		name         string
		mode         domain.OrchestratorMode
		orchestrator bool
	}{
		{"V1", domain.OrchestratorModeV1, true},
		{"V2 with no orchestrator running", domain.OrchestratorModeV2, false},
	} {
		for _, from := range []string{"mer-worker", "mer-sub"} {
			for _, parent := range []domain.SessionID{"", "mer-other"} {
				m, st, _ := workerStartsManager(t, tc.mode)
				if !tc.orchestrator {
					rec := st.sessions["mer-0"]
					rec.IsTerminated = true
					st.sessions["mer-0"] = rec
				}
				rec, _, _, err := m.Spawn(caller.With(ctx, from), workerStart(parent, ""))
				if err != nil || rec.ParentSessionID != parent {
					t.Errorf("%s from %s: parent %q, %v; want %q as named", tc.name, from, rec.ParentSessionID, err, parent)
				}
			}
		}
	}
}
