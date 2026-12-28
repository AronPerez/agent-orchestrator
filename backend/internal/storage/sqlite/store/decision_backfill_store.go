package store

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// staleRecommendWhySQL finds calls whose raised entry gives a reason for the
// recommendation that their read model does not have: a daemon from before
// the field stored the synced entry and projected it without the field.
const staleRecommendWhySQL = `SELECT DISTINCT calls.call_id
FROM decision_calls AS calls
JOIN decision_entries AS raised ON raised.call_id = calls.call_id AND raised.kind = 'raised'
WHERE COALESCE(json_extract(raised.payload, '$.recommendWhy'), '') <> ''
  AND COALESCE(json_extract(calls.body, '$.raised.recommendWhy'), '') = ''`

// BackfillDecisionRecommendWhy re-projects the calls whose read model was
// written before the reason for a recommendation was understood, so the
// reason shows and is found by search. It returns how many it rewrote.
func (s *Store) BackfillDecisionRecommendWhy(ctx context.Context) (int, error) {
	return s.reprojectDecisionCallsFrom(ctx, staleRecommendWhySQL, "recommendation reason")
}

// reprojectDecisionCallsFrom re-projects each call that query names, for a read
// model that lacks what is missing.
func (s *Store) reprojectDecisionCallsFrom(ctx context.Context, query, missing string) (int, error) {
	ids, err := s.decisionCallIDs(ctx, query)
	if err != nil {
		return 0, errors.Errorf("find decision calls missing their %s: %w", missing, err)
	}
	changed := 0
	var errs []error
	for _, id := range ids {
		if _, _, err := s.ReprojectDecisionCall(ctx, id); err != nil {
			errs = append(errs, err)
			continue
		}
		changed++
	}
	return changed, errors.Join(errs...)
}

func (s *Store) decisionCallIDs(ctx context.Context, query string) ([]string, error) {
	rows, err := s.readDB.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
