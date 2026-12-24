package sessioncontract

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// waitHolds reports a worker whose newest report says it is waiting: its quiet
// spell is expected, until the wait's length runs out if it named one.
func (c *Coordinator) waitHolds(ctx context.Context, id domain.SessionID, now time.Time) (bool, error) {
	latest, found, err := c.store.GetLatestReportBySession(ctx, id)
	if err != nil || !found || latest.State != domain.ReportWaiting {
		return false, err
	}
	until := latest.WaitingUntil()
	return until.IsZero() || now.Before(until), nil
}
