package report

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

type stoppedReportStore interface {
	MakeStoppedReportsDue(ctx context.Context, target domain.SessionID, at time.Time) (int, error)
}

// SendStopped delivers the reports for target that a person's Stop put back, as
// a message of their own. Only an orchestrator's messages take reports along, so
// a worker that started others gets them this way.
func (c *Coordinator) SendStopped(ctx context.Context, target domain.SessionID) error {
	if c == nil {
		return nil
	}
	store, ok := c.store.(stoppedReportStore)
	if !ok {
		return nil
	}
	n, err := store.MakeStoppedReportsDue(ctx, target, c.now().UTC())
	if err == nil && n > 0 {
		c.Wake()
	}
	return err
}
