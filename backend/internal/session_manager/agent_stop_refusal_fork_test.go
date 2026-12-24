package sessionmanager

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func TestRefusedOrchestratorStopSaysTheAgentWasNotStopped(t *testing.T) {
	ends := map[string]func(*Manager, context.Context, domain.SessionID) error{
		"restart": (*Manager).RetireForReplacement,
		"archive": func(m *Manager, ctx context.Context, id domain.SessionID) error {
			_, err := m.RequestKill(ctx, id)
			return err
		},
	}
	for name, end := range ends {
		t.Run(name, func(t *testing.T) {
			lab := newOrchestratorRestartLab(t)
			lab.manager.chat = failingStopLauncher{realQueueDrainLauncher{integrationChatLauncher{service: lab.chat}}}
			err := end(lab.manager, context.Background(), lab.first.ID)
			if !errors.Is(err, ErrAgentStopUnconfirmed) || !errors.Is(err, ports.ErrChatRecoveryInconclusive) {
				t.Fatalf("%s = %v, want ErrAgentStopUnconfirmed on top of ErrChatRecoveryInconclusive", name, err)
			}
		})
	}
}

// A ticket worker's waiting messages are not kept when its stop is refused, so it
// must not get the refusal whose text says they were.
func TestRefusedWorkerStopIsNotTheOrchestratorRefusal(t *testing.T) {
	m, _, db, rec, _, _ := ticketOwnershipFixture(t, "failed", "live", "matching")
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `UPDATE sessions SET session_mode='chat',runtime_handle_id='',runtime_launch_id='',controller_generation='current-controller' WHERE id=?`, rec.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(json_remove(recovery_state,'$.runtimeLaunchId','$.runtimeHandleIds'),'$.controllerPossible',json('true'),'$.controllerGeneration','current-controller') WHERE session_id=?`, rec.ID); err != nil {
		t.Fatal(err)
	}
	m.chat = &failingStopChatLauncher{recordingLauncher: &recordingLauncher{}, err: errors.New("stop failed")}

	_, err := m.Kill(ctx, rec.ID)
	if err == nil || errors.Is(err, ErrAgentStopUnconfirmed) {
		t.Fatalf("worker kill = %v, want a refusal that is not ErrAgentStopUnconfirmed", err)
	}
}
