package session

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func TestBothStartsPassTheManagerOnAndExplainARefusal(t *testing.T) {
	ctx := context.Background()
	for name, start := range map[string]func(*Service) error{
		"spawn": func(s *Service) error {
			_, _, _, err := s.Spawn(ctx, ports.SpawnConfig{ProjectID: "ao", Kind: domain.KindWorker, Harness: domain.HarnessCodex, ManagerSessionID: "ao-3"})
			return err
		},
		"new task": func(s *Service) error {
			_, err := s.DelegateTask(ctx, DelegateTaskInput{ProjectID: "ao", Brief: "Fix it", ManagerSessionID: "ao-3"})
			return err
		},
	} {
		st := newFakeStore()
		st.projects["ao"] = domain.ProjectRecord{ID: "ao"}
		cmd := &fakeCommander{}
		svc := &Service{store: st, manager: cmd}
		if err := start(svc); err != nil || cmd.spawnedCfg.ManagerSessionID != "ao-3" {
			t.Errorf("%s: manager %q, err %v", name, cmd.spawnedCfg.ManagerSessionID, err)
		}
		cmd.spawnErr = errors.Errorf("spawn: %w", &domain.ManagerChangeRefusedError{Reason: domain.ManagerRefusedClosed, Session: "ao-3"})
		var refused *apierr.Error
		if err := start(svc); !errors.As(err, &refused) || refused.Code != "MANAGER_CLOSED" || refused.Message != "Session ao-3 is closed. Name an open manager." {
			t.Errorf("%s: refusal = %v", name, err)
		}
	}
}

// Asking for an orchestrator returns the running one, which must not hide the refusal.
func TestAnOrchestratorIsNotStartedUnderAManager(t *testing.T) {
	st := newFakeStore()
	st.projects["ao"] = domain.ProjectRecord{ID: "ao"}
	st.sessions["ao-1"] = domain.SessionRecord{ID: "ao-1", ProjectID: "ao", Kind: domain.KindOrchestrator}
	cmd := &fakeCommander{}
	_, _, _, err := (&Service{store: st, manager: cmd}).Spawn(context.Background(), ports.SpawnConfig{ProjectID: "ao", Kind: domain.KindOrchestrator, ManagerSessionID: "ao-3"})
	var refused *apierr.Error
	if !errors.As(err, &refused) || refused.Code != "MANAGER_WORKERS_ONLY" || cmd.spawnCalls != 0 {
		t.Fatalf("err = %v, starts = %d", err, cmd.spawnCalls)
	}
}

type earlyStartCommander struct {
	fakeCommander
	early ports.SpawnConfig
}

func (c *earlyStartCommander) StartTaskAgent(_ domain.TaskPreparationToken, cfg ports.SpawnConfig) {
	c.early = cfg
}
func (c *earlyStartCommander) StopTaskAgent(domain.TaskPreparationToken) {}

func TestTheEarlyStartPassesTheManagerOn(t *testing.T) {
	cmd := &earlyStartCommander{}
	(&Service{store: newFakeStore(), manager: cmd}).SetTaskAgent(context.Background(), "prep", &DelegateTaskInput{ManagerSessionID: "ao-3"})
	if cmd.early.ManagerSessionID != "ao-3" {
		t.Errorf("manager = %q", cmd.early.ManagerSessionID)
	}
}
