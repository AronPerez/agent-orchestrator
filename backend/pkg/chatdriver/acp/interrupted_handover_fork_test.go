package acp

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// The first message has left the queue and no agent turn is stored for it yet.
const whileHandedOver = "while the first message is handed over"

// BindTurnToProvider ends the caller like reach, but at once: it holds the controller's send lock.
func (s startStore) BindTurnToProvider(ctx context.Context, turnID, providerTurnID string, now time.Time) error {
	if s.task.killAt == whileHandedOver {
		s.task.killed <- struct{}{}
		runtime.Goexit()
	}
	return s.Store.BindTurnToProvider(ctx, turnID, providerTurnID, now)
}

// The service cannot say later whether the agent got the message, so it reads as failed
// and is not sent again. The start is over and the next message goes out.
func TestAStartKilledWhileItsFirstMessageIsHandedOverTakesTheNextOne(t *testing.T) {
	s := newStartingTask(t, domain.HarnessQwen)
	s.spawnAndKill(whileHandedOver, false, ports.SpawnConfig{Prompt: "first", Attachments: picture()})
	s.kill()
	if turns := s.turns(); len(turns) != 1 || turns[0].State != domain.TurnStateRunning || turns[0].ProviderTurnID != "" {
		t.Fatalf("not killed during the hand-over: %+v", turns)
	}
	s.startAgain()
	s.requireStart(domain.SessionProvisionReady)
	s.waitForTurns(domain.TurnStateFailed)
	if got := s.arrived(); got != 0 {
		t.Fatalf("the agent got %d messages, want none: nothing is sent again by itself", got)
	}
	s.say("next")
	s.waitForArrival(1)
	s.waitForTurns(domain.TurnStateFailed, domain.TurnStateRunning)
}
