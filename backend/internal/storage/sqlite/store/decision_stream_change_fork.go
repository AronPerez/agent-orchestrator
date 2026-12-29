package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// MoveWaitingDecisions records the stream of every waiting question raised on
// origin that belongs to another one than its ledger says, and returns how many.
func (s *Store) MoveWaitingDecisions(ctx context.Context, origin string, now time.Time) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	moved := 0
	err := s.inTx(ctx, "move waiting decisions", func(q *gen.Queries) error {
		waiting, err := waitingDecisions(ctx, q, origin)
		if err != nil {
			return err
		}
		for project, calls := range waiting {
			changed, err := moveDecisions(ctx, q, project, calls, now)
			if err != nil {
				return err
			}
			moved += len(changed)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return moved, nil
}

// waitingDecisions returns origin's waiting questions by project.
func waitingDecisions(ctx context.Context, q *gen.Queries, origin string) (map[domain.ProjectID][]domain.DecisionCall, error) {
	if origin == "" {
		return nil, nil
	}
	rows, err := q.ListDecisionCallsByState(ctx, gen.ListDecisionCallsByStateParams{State: string(domain.DecisionStateNeedsYou), Limit: -1})
	if err != nil {
		return nil, errors.Errorf("list waiting decisions: %w", err)
	}
	calls, err := decisionCallsFromGen(rows)
	if err != nil {
		return nil, err
	}
	waiting := map[domain.ProjectID][]domain.DecisionCall{}
	for _, call := range calls {
		if call.Origin == origin && call.Raised.ProjectID != "" {
			waiting[call.Raised.ProjectID] = append(waiting[call.Raised.ProjectID], call)
		}
	}
	return waiting, nil
}

// moveDecisions records the new stream of each call that has one and returns
// those calls as they are now.
func moveDecisions(ctx context.Context, q *gen.Queries, project domain.ProjectID, calls []domain.DecisionCall, now time.Time) ([]domain.DecisionCall, error) {
	if project == "" || len(calls) == 0 {
		return nil, nil
	}
	rows, err := q.ListSessionsByProject(ctx, optionalProjectID(project))
	if err != nil {
		return nil, errors.Errorf("list sessions for %s: %w", project, err)
	}
	streams := domain.NewDecisionStreams(mapListSessionsByProjectRows(rows))
	var moved []domain.DecisionCall
	for _, call := range calls {
		change, ok := streams.ChangeFor(call)
		if !ok {
			continue
		}
		payload, err := json.Marshal(change)
		if err != nil {
			return nil, err
		}
		_, current, err := appendDecisionEntry(ctx, q, domain.DecisionEntry{
			ID: "dent_" + uuid.NewString(), Origin: call.Origin, CallID: call.ID, Kind: domain.DecisionKindStreamChanged,
			Payload: payload, WrittenAt: now.UTC(), AuthorKind: domain.DecisionAuthorSystem,
		}, now)
		if err != nil {
			return nil, errors.Errorf("move decision %s: %w", call.ID, err)
		}
		moved = append(moved, current)
	}
	return moved, nil
}

// staleStreamSQL finds calls whose read model is not in the stream their newest
// change names: a version that did not know such entries stored it.
const staleStreamSQL = `SELECT calls.call_id
FROM decision_calls AS calls
JOIN decision_entries AS newest ON newest.id = (
    SELECT id FROM decision_entries
    WHERE call_id = calls.call_id AND kind = 'stream_changed'
    ORDER BY stamp_wall DESC, stamp_counter DESC, origin DESC, id DESC LIMIT 1
)
WHERE calls.call_id IN (SELECT call_id FROM decision_entries WHERE kind = 'stream_changed')
  AND json_extract(newest.payload, '$.streamSessionId') <> calls.stream_session_id`

// BackfillDecisionStreams re-projects the calls whose read model was written
// before a change of stream was understood. It returns how many it rewrote.
func (s *Store) BackfillDecisionStreams(ctx context.Context) (int, error) {
	return s.reprojectDecisionCallsFrom(ctx, staleStreamSQL, "stream")
}
