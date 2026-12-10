package daemon

import (
	"context"
	"log/slog"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/observe"
	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
	agentsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/agent"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/agentaccounts"
	backlogsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/backlog"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
)

// backlogTickInterval is the scheduler cadence between nudges.
const backlogTickInterval = 15 * time.Second

// backlogCapacity is what the scheduler asks before a start: the machine's
// memory pressure and the account a new session would run on.
type backlogCapacity struct {
	accounts *agentaccounts.Service
	sessions *sessionsvc.Service
	agents   *agentsvc.Service
}

func (c backlogCapacity) DefaultHarness(ctx context.Context, read bool) domain.AgentHarness {
	if read {
		return c.sessions.LaunchableProjectAgent(ctx)
	}
	// The queue list must not wait on an agent's CLI.
	cached, err := c.agents.CachedReadiness(ctx)
	if err != nil {
		return ""
	}
	return domain.PreferredInstalledProjectAgent(cached.Agents)
}

func (c backlogCapacity) MemoryCritical(context.Context) bool {
	// A platform that reports no pressure holds nothing.
	pressure, err := procmem.ReadPressure()
	return err == nil && pressure.Critical()
}

func (c backlogCapacity) AccountFull(ctx context.Context, harness domain.AgentHarness, model string, read bool) (bool, *time.Time) {
	if c.accounts == nil {
		return false, nil
	}
	return c.accounts.NewSessionFull(ctx, harness, model, read)
}

// startBacklog repairs crash-interrupted backlog claims, then runs the
// scheduler: every backlogTickInterval, and right after a task is queued,
// bumped or removed. Reconciliation is best effort so one bad row cannot
// prevent daemon readiness.
func startBacklog(ctx context.Context, service *backlogsvc.Service, logger *slog.Logger) <-chan struct{} {
	if err := service.Reconcile(ctx); err != nil {
		logger.Warn("backlog startup reconciliation completed with errors", "err", err)
	}
	poll := func(ctx context.Context) error { return service.Tick(ctx, time.Now()) }
	pollDone := observe.StartTriggeredPollLoop(ctx, backlogTickInterval, service.Nudges(), poll, logger, "backlog")
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-pollDone
		service.WaitForLaunches()
	}()
	return done
}
