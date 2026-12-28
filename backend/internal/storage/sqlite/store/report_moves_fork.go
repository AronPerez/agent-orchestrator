package store

import (
	"context"
	"sync"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// reportMoves holds the reports that went to a new manager until they are routed
// there. Until then ClaimPendingReportBatch claims nothing.
type reportMoves struct {
	mu       sync.Mutex
	open     map[*gen.Queries][]string // by transaction, not committed yet
	waiting  []string
	listener func()
}

func (m *reportMoves) add(q *gen.Queries, id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.open == nil {
		m.open = map[*gen.Queries][]string{}
	}
	m.open[q] = append(m.open[q], id)
}

// end closes the transaction q. Only what it committed has moved.
func (m *reportMoves) end(q *gen.Queries, committed bool) {
	m.mu.Lock()
	ids, listener := m.open[q], m.listener
	delete(m.open, q)
	announce := committed && len(ids) > 0 && listener != nil
	if announce {
		m.waiting = append(m.waiting, ids...)
	}
	m.mu.Unlock()
	if announce {
		listener()
	}
}

func (m *reportMoves) unrouted() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.waiting
}

func (m *reportMoves) taken(n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.waiting = m.waiting[n:]
}

// OnReportsMoved registers who routes the reports that go to a new manager, with
// TakeMovedReports. It runs before the write lock is released, so it must only hand off.
func (s *Store) OnReportsMoved(listener func()) {
	s.moves.mu.Lock()
	defer s.moves.mu.Unlock()
	s.moves.listener = listener
}

// TakeMovedReports returns the moved reports that still wait, once. The caller
// must route them before the next claim.
func (s *Store) TakeMovedReports(ctx context.Context) ([]domain.ReportRecord, error) {
	if len(s.moves.unrouted()) == 0 {
		return nil, nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	ids := s.moves.unrouted()
	var out []domain.ReportRecord
	for _, id := range ids {
		rec, ok, err := s.GetReport(ctx, id)
		if err != nil {
			return nil, err
		}
		if ok && rec.DeliveryState == domain.ReportPending {
			out = append(out, rec)
		}
	}
	s.moves.taken(len(ids))
	return out, nil
}
