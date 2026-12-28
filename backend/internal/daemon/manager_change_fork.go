package daemon

import (
	"context"
	"log/slog"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/managerchange"
)

type movedReportStore interface {
	managerchange.Store
	OnReportsMoved(listener func(ids []string))
	MovedReports(ctx context.Context, ids []string) ([]domain.ReportRecord, error)
}

type managerNoticeSender interface {
	SendWithClientMessageID(ctx context.Context, id domain.SessionID, message, clientMessageID string) error
}

// managerChangeDeps are the parts of report delivery that a manager change uses.
type managerChangeDeps struct {
	store     movedReportStore
	sessions  managerNoticeSender
	exclusive func(context.Context, func()) error
	arrived   func(context.Context, domain.ReportRecord)
	wake      func()
	log       *slog.Logger
}

// newManagerChanges handles each report that moved to a new manager as one that
// just arrived there.
func newManagerChanges(ctx context.Context, d managerChangeDeps) *managerchange.Service {
	d.store.OnReportsMoved(func(ids []string) {
		// The write that moved them has not ended yet.
		go func() {
			if err := d.routeMoved(ctx, ids); err != nil && ctx.Err() == nil {
				d.log.Warn("reports of a new manager not routed; delivered at their usual time", "reports", len(ids), "error", err)
			}
			d.wake()
		}()
	})
	return managerchange.New(managerchange.Deps{Store: d.store, Send: d.sessions.SendWithClientMessageID, Logger: d.log})
}

func (d managerChangeDeps) routeMoved(ctx context.Context, ids []string) error {
	var readErr error
	err := d.exclusive(ctx, func() {
		reports, err := d.store.MovedReports(ctx, ids)
		if err != nil {
			readErr = err
			return
		}
		for _, report := range reports {
			d.arrived(ctx, report)
		}
	})
	if err != nil {
		return err
	}
	return readErr
}
