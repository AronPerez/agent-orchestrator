package store

import (
	"context"
	"encoding/json"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const decisionCallsByOriginTurnSQL = `
SELECT body FROM decision_calls
WHERE json_extract(body, '$.raised.originTurnId') IN (SELECT value FROM json_each(?))
ORDER BY raised_at, call_id`

// ListDecisionCallsByOriginTurn returns the calls raised from any of the turns, oldest first.
func (s *Store) ListDecisionCallsByOriginTurn(ctx context.Context, turnIDs []string) ([]domain.DecisionCall, error) {
	wanted, err := json.Marshal(turnIDs)
	if err != nil {
		return nil, errors.Errorf("encode turn ids: %w", err)
	}
	rows, err := s.readDB.QueryContext(ctx, decisionCallsByOriginTurnSQL, string(wanted))
	if err != nil {
		return nil, errors.Errorf("list decision calls by turn: %w", err)
	}
	defer func() { _ = rows.Close() }()
	calls := make([]domain.DecisionCall, 0)
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, errors.Errorf("scan decision call by turn: %w", err)
		}
		var call domain.DecisionCall
		if err := json.Unmarshal([]byte(body), &call); err != nil {
			return nil, errors.Errorf("decode decision call by turn: %w", err)
		}
		calls = append(calls, call)
	}
	if err := rows.Err(); err != nil {
		return nil, errors.Errorf("list decision calls by turn: %w", err)
	}
	return calls, nil
}
