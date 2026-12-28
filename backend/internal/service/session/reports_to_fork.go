package session

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// reportReceivers works out who gets the reports of the sessions in one read.
type reportReceivers struct {
	service *Service
	// rows are the sessions already read, and hold every open one when everyOpen
	// is set; without rows, the open ones are read when one is needed.
	rows      []domain.SessionRecord
	everyOpen bool

	// managers has nil for a session that does not exist.
	managers      map[domain.SessionID]*domain.SessionRecord
	orchestrators map[domain.ProjectID][]domain.SessionRecord
}

func (s *Service) newReportReceivers(rows []domain.SessionRecord, everyOpen bool) *reportReceivers {
	r := &reportReceivers{service: s, rows: rows, everyOpen: everyOpen, managers: make(map[domain.SessionID]*domain.SessionRecord, len(rows))}
	for i := range rows {
		r.managers[rows[i].ID] = &rows[i]
	}
	return r
}

func (r *reportReceivers) of(ctx context.Context, worker domain.SessionRecord) (*domain.SessionReportsTo, error) {
	if worker.Kind == domain.KindOrchestrator {
		return nil, nil
	}
	fromSubagent := worker.Kind == domain.KindSubagent
	manager, err := r.manager(ctx, worker.Manager(), fromSubagent)
	if err != nil {
		return nil, err
	}
	if manager == nil {
		manager = &domain.SessionRecord{}
	}
	target := domain.ReportTarget(worker, *manager, manager.ID != "")
	receiver, _, err := domain.ReportReceiver(target, *manager, target != "" && manager.TakesReports() && r.accepts(*manager), fromSubagent, func() (domain.SessionRecord, bool, error) {
		return r.orchestrator(ctx, worker.ProjectID)
	})
	if err != nil {
		return nil, err
	}
	return &domain.SessionReportsTo{SessionID: receiver.ID}, nil
}

// manager is nil when the session does not exist, or when it is closed and that makes no difference.
func (r *reportReceivers) manager(ctx context.Context, id domain.SessionID, fromSubagent bool) (*domain.SessionRecord, error) {
	known, read := r.managers[id]
	if read || id == "" || (r.everyOpen && !fromSubagent) {
		return known, nil
	}
	rec, found, err := r.service.store.GetSession(ctx, id)
	if err != nil {
		return nil, err
	}
	if found {
		known = &rec
	}
	r.managers[id] = known
	return known, nil
}

func (r *reportReceivers) accepts(rec domain.SessionRecord) bool {
	manager, ok := r.service.manager.(interface {
		AcceptsSemantic(domain.SessionRecord) bool
	})
	return !ok || manager.AcceptsSemantic(rec)
}

func (r *reportReceivers) orchestrator(ctx context.Context, project domain.ProjectID) (domain.SessionRecord, bool, error) {
	if r.orchestrators == nil {
		if r.rows == nil {
			open, err := r.service.store.ListLiveSessions(ctx)
			if err != nil {
				return domain.SessionRecord{}, false, err
			}
			r.rows = open
		}
		r.orchestrators = map[domain.ProjectID][]domain.SessionRecord{}
		for _, rec := range r.rows {
			if rec.Kind == domain.KindOrchestrator {
				r.orchestrators[rec.ProjectID] = append(r.orchestrators[rec.ProjectID], rec)
			}
		}
	}
	active, found := domain.ActiveOrchestrator(r.orchestrators[project])
	return active, found, nil
}
