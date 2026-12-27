package report

import (
	"context"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

type stoppedReportStore interface {
	MakeStoppedReportsDue(ctx context.Context, target domain.SessionID, at time.Time) (int, error)
	MarkStoppedReportBatchSent(ctx context.Context, projectID domain.ProjectID, token string) error
}

// markSent records, before a wake is submitted with batch, that the chat may
// have it from then on, so that a retry uses the same key.
func (c *Coordinator) markSent(ctx context.Context, batch PreparedBatch) error {
	if !strings.HasPrefix(batch.ID, domain.ReportBatchStoppedPrefix) {
		return nil
	}
	store, ok := c.store.(stoppedReportStore)
	if !ok {
		return nil
	}
	return store.MarkStoppedReportBatchSent(ctx, batch.ProjectID, batch.Token)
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
