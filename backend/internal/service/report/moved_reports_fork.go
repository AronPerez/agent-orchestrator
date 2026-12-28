package report

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

type movedReportStore interface {
	OnReportsMoved(listener func())
	TakeMovedReports(ctx context.Context) ([]domain.ReportRecord, error)
}

// RouteMovedReports has route handle each report that went to a new manager as
// one that just arrived there. It runs with delivery paused, before the next
// claim, and must not call the coordinator except Wake.
func (c *Coordinator) RouteMovedReports(route func(context.Context, domain.ReportRecord)) {
	moved, ok := c.store.(movedReportStore)
	if !ok {
		return
	}
	c.mu.Lock()
	c.routeMovedReport = route
	c.mu.Unlock()
	moved.OnReportsMoved(c.Wake)
}

func (c *Coordinator) routeMoved(ctx context.Context) error {
	moved, ok := c.store.(movedReportStore)
	if !ok {
		return nil
	}
	reports, err := moved.TakeMovedReports(ctx)
	if c.routeMovedReport == nil {
		return err // They go out at their usual time.
	}
	for _, report := range reports {
		c.routeMovedReport(ctx, report)
	}
	return err
}

// claimRouted claims lane's next batch once every moved report is routed.
func (c *Coordinator) claimRouted(ctx context.Context, lane domain.ReportLane) (PreparedBatch, error) {
	for {
		if err := c.routeMoved(ctx); err != nil {
			return PreparedBatch{}, err
		}
		batch, err := c.claim(ctx, lane)
		if !errors.Is(err, domain.ErrMovedReportsUnrouted) {
			return batch, err
		}
	}
}
