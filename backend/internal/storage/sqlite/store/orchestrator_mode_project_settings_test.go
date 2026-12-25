package store_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestSwitchingOrchestratorV2OnAndOffKeepsEveryProjectSetting(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	seedProject(t, s, "recipes")
	project, _, err := s.GetProject(ctx, "recipes")
	if err != nil {
		t.Fatal(err)
	}
	project.DisplayName = "recipes-app"
	project.Config.DefaultBranch = "develop"
	project.Config.SessionPrefix = "cook"
	project.Config.BrowserTemporary = true
	project.Config.WorkerContracts.StallMinutes = 20
	project.Config.Concurrency = domain.AutomatedSessionLimits{MaxConcurrent: 4, MaxStartsPerPass: 1}
	project.Config.Autonomy = domain.AutonomyConfig{Mode: domain.AutonomyObserve, Reserved: []domain.DecisionKindID{"credentials", domain.DecisionKindOther}, ReservedExplicit: true}
	if err := s.UpsertProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	saved, _, err := s.GetProject(ctx, "recipes")
	if err != nil {
		t.Fatal(err)
	}

	for _, mode := range []domain.OrchestratorMode{domain.OrchestratorModeV2, domain.OrchestratorModeV1} {
		if err := s.SetOrchestratorMode(ctx, mode, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		settings, err := s.GetAppSettings(ctx)
		if err != nil || settings.OrchestratorMode != mode {
			t.Fatalf("mode = %q, want %q, err=%v", settings.OrchestratorMode, mode, err)
		}
		got, _, err := s.GetProject(ctx, "recipes")
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, saved) {
			t.Fatalf("project changed under %s:\n got %+v\nwant %+v", mode, got, saved)
		}
	}
}
