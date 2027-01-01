package store

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// ListReleasedReviewsWithOpenTurns returns the reviews with an open turn whose chat
// has no owner or whose worker has ended, also when they are archived or work in a
// terminal by now.
func (s *Store) ListReleasedReviewsWithOpenTurns(ctx context.Context) ([]string, error) {
	ids, err := s.qr.ListReleasedReviewsWithOpenTurns(ctx)
	if err != nil {
		return nil, errors.Errorf("list released reviews with open turns: %w", err)
	}
	return ids, nil
}
