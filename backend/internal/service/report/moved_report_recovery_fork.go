package report

import (
	"context"
	"time"
)

type movedRecoveryStore interface {
	ExpireRecoveredMovedReports(context.Context, time.Time, time.Time) (time.Time, error)
}

func (c *Coordinator) expireRecoveredMoves(ctx context.Context) (time.Time, error) {
	store, ok := c.store.(movedRecoveryStore)
	if !ok {
		return time.Time{}, nil
	}
	return store.ExpireRecoveredMovedReports(ctx, c.recoveryStarted, c.now().UTC())
}

func (c *Coordinator) movedRecoveryDelay(next time.Time, delay time.Duration) time.Duration {
	if next.IsZero() {
		return delay
	}
	wait := next.Sub(c.now().UTC())
	if wait < 0 {
		wait = 0
	}
	if delay < 0 || wait < delay {
		return wait
	}
	return delay
}
