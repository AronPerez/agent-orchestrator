package daemon

import (
	"context"
	"log/slog"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/observe"
	backlogsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/backlog"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

// backlogTickInterval is the scheduler cadence between nudges.
const backlogTickInterval = 15 * time.Second

// startBacklog repairs crash-interrupted backlog claims, then runs the
// scheduler: every backlogTickInterval, and right after a task is queued,
// bumped or removed. Reconciliation is best effort so one bad row cannot
// prevent daemon readiness.
func startBacklog(ctx context.Context, store *sqlite.Store, spawner backlogsvc.SessionSpawner, logger *slog.Logger) (*backlogsvc.Service, <-chan struct{}) {
	service := backlogsvc.New(backlogsvc.Deps{Store: store, Spawner: spawner, Logger: logger})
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
	return service, done
}
