package report

import (
	"context"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

type stoppedReportStore interface {
	MakeStoppedReportsDue(ctx context.Context, target domain.SessionID, turnID string, at time.Time) (int, error)
	MarkStoppedReportBatchSent(ctx context.Context, projectID domain.ProjectID, token string) error
}

// markSent records, before a wake is submitted with batch, that the chat may
// have it from then on, so that a retry uses the same key. batch.ID stays the
// saved one, which a notice of a cut-off wake names.
func (c *Coordinator) markSent(ctx context.Context, batch *PreparedBatch) error {
	if !strings.HasPrefix(batch.ID, domain.ReportBatchStoppedPrefix) || strings.Contains(batch.ID, domain.ReportBatchSentMark) {
		return nil
	}
	store, ok := c.store.(stoppedReportStore)
	if !ok {
		return nil
	}
	if err := store.MarkStoppedReportBatchSent(ctx, batch.ProjectID, batch.Token); err != nil {
		return err
	}
	batch.ID += domain.ReportBatchSentMark
	return nil
}

// SendStopped delivers the reports for target that a person's Stop put back, as
// a message of their own behind turnID. Only an orchestrator's messages take
// reports along, so a worker that started others gets them this way.
func (c *Coordinator) SendStopped(ctx context.Context, target domain.SessionID, turnID string) error {
	if c == nil {
		return nil
	}
	store, ok := c.store.(stoppedReportStore)
	if !ok {
		return nil
	}
	n, err := store.MakeStoppedReportsDue(ctx, target, turnID, c.now().UTC())
	if err == nil && n > 0 {
		c.Wake()
	}
	return err
}
