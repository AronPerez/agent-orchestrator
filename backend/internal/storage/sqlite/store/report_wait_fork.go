package store

import (
	"context"
	"encoding/json"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// ListSessionWaits returns the current wait of each requested session that has one.
func (s *Store) ListSessionWaits(ctx context.Context, ids []domain.SessionID) (map[domain.SessionID]domain.SessionWaitingOn, error) {
	out := make(map[domain.SessionID]domain.SessionWaitingOn)
	if len(ids) == 0 {
		return out, nil
	}
	encoded, err := json.Marshal(ids)
	if err != nil {
		return nil, errors.Errorf("marshal session ids: %w", err)
	}
	rows, err := s.qr.ListWaitsBySessions(ctx, string(encoded))
	if err != nil {
		return nil, errors.Errorf("list session waits: %w", err)
	}
	for _, row := range rows {
		id := domain.SessionID(row.SessionID)
		if _, found := out[id]; !found {
			out[id] = domain.SessionWaitingOn{SessionID: domain.SessionID(row.WaitingOnSessionID), ReportID: row.ID, Note: row.Note, Since: row.CreatedAt}
		}
	}
	return out, nil
}
