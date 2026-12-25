package project_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/project"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestManager_NoAgentChangesWhetherWorkersMayStartWorkersInV1OrV2(t *testing.T) {
	store, err := sqlitetest.Open(t.TempDir())
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.UpsertProject(context.Background(), domain.ProjectRecord{
		ID: "web", Path: filepath.Join(t.TempDir(), "web"), DisplayName: "Web", RegisteredAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	mode := domain.OrchestratorModeV1
	m := project.NewWithDeps(project.Deps{Store: store, OrchestratorMode: func(context.Context) (domain.OrchestratorMode, error) { return mode, nil }})
	user := context.Background()
	// The project's own orchestrator, the agent that may change the most.
	orchestrator, err := store.CreateSession(user, domain.SessionRecord{ProjectID: "web", Kind: domain.KindOrchestrator, Harness: domain.HarnessClaudeCode})
	if err != nil {
		t.Fatal(err)
	}
	agent := caller.With(user, string(orchestrator.ID))
	save := map[string]func(context.Context, domain.ProjectConfig) error{
		"SetConfig": func(ctx context.Context, cfg domain.ProjectConfig) error {
			_, err := m.SetConfig(ctx, "web", project.SetConfigInput{Config: cfg})
			return err
		},
		"UpdateSettings": func(ctx context.Context, cfg domain.ProjectConfig) error {
			_, err := m.UpdateSettings(ctx, "web", project.UpdateSettingsInput{DisplayName: "Web", Config: cfg})
			return err
		},
	}
	stored := func() bool {
		row, ok, err := store.GetProject(user, "web")
		if err != nil || !ok {
			t.Fatalf("load project: ok=%v err=%v", ok, err)
		}
		return row.Config.WorkersMayStartWorkers
	}
	on := domain.ProjectConfig{WorkersMayStartWorkers: true}
	for _, mode = range []domain.OrchestratorMode{domain.OrchestratorModeV1, domain.OrchestratorModeV2} {
		for route, write := range save {
			wantCode(t, write(agent, on), "WORKER_STARTS_USER_ONLY")
			if stored() {
				t.Fatalf("%s %s: an agent turned the setting on", mode, route)
			}
			if err := write(user, on); err != nil {
				t.Fatalf("%s %s by the user: %v", mode, route, err)
			}
			// Turned off outright, and cleared with the rest of the config.
			wantCode(t, write(agent, domain.ProjectConfig{AgentRules: "be brief"}), "WORKER_STARTS_USER_ONLY")
			wantCode(t, write(agent, domain.ProjectConfig{}), "WORKER_STARTS_USER_ONLY")
			withRules := on
			withRules.AgentRules = "be brief"
			if err := write(agent, withRules); err != nil {
				t.Fatalf("%s %s: an agent writing the setting back unchanged: %v", mode, route, err)
			}
			if !stored() {
				t.Fatalf("%s %s: the user's setting was lost", mode, route)
			}
			if err := write(user, domain.ProjectConfig{}); err != nil {
				t.Fatal(err)
			}
		}
		_, err := m.Add(agent, project.AddInput{Path: gitRepo(t), Config: &on})
		wantCode(t, err, "WORKER_STARTS_USER_ONLY")
		name := "Owned"
		_, err = m.Add(agent, project.AddInput{Name: &name, Config: &on})
		wantCode(t, err, "WORKER_STARTS_USER_ONLY")
	}
	added, err := m.Add(user, project.AddInput{Path: gitRepo(t), Config: &on})
	if err != nil || added.Config == nil || !added.Config.WorkersMayStartWorkers {
		t.Fatalf("add by the user = %+v, %v, want the setting kept", added.Config, err)
	}
}
