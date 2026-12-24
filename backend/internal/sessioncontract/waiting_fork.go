package sessioncontract

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// Waiting reports a worker whose quiet spell is expected: its newest report says
// it is waiting, nobody has given it new direction since, and the wait's length,
// if it named one, has not run out.
func Waiting(rec domain.SessionRecord, latest domain.ReportRecord, now time.Time) bool {
	if latest.State != domain.ReportWaiting || receivedDirectionAfter(rec, latest.CreatedAt) {
		return false
	}
	until := latest.WaitingUntil()
	return until.IsZero() || now.Before(until)
}

// waitHolds applies Waiting in Orchestrator V2. V1 nudges a waiting worker.
func (c *Coordinator) waitHolds(ctx context.Context, rec domain.SessionRecord, now time.Time) (bool, error) {
	if c.mode == nil || c.mode(ctx).WithDefault() != domain.OrchestratorModeV2 {
		return false, nil
	}
	latest, _, err := c.store.GetLatestReportBySession(ctx, rec.ID)
	if err != nil {
		return false, err
	}
	return Waiting(rec, latest, now), nil
}
