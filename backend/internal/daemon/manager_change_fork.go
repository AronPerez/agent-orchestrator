package daemon

import (
	"context"
	"log/slog"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/managerchange"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
)

type managerNoticeSender interface {
	SendWithClientMessageID(ctx context.Context, id domain.SessionID, message, clientMessageID string) error
}

// managerChangeDeps are the parts of report delivery that a manager change uses.
type managerChangeDeps struct {
	store    managerchange.Store
	sessions managerNoticeSender
	reports  *reportsvc.Coordinator
	arrived  func(context.Context, domain.ReportRecord)
	hostID   string
	log      *slog.Logger
}

// newManagerChanges handles each report that moved to a new manager as one that
// just arrived there.
func newManagerChanges(d managerChangeDeps) *managerchange.Service {
	d.reports.RouteMovedReports(d.arrived)
	return managerchange.New(managerchange.Deps{Store: d.store, Send: d.sessions.SendWithClientMessageID, LedgerOrigin: d.hostID, Logger: d.log})
}
