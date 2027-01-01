package chat

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

type releasedReviewStore interface {
	ListReleasedReviewsWithOpenTurns(context.Context) ([]string, error)
}

// LookForReleasedReviewers finds the reviewers that were given up before a service
// start, or whose worker has ended, and still have a turn open. The looks for them
// ended with the service, and the recovery brings back only those that still work in
// their chat.
func (s *Service) LookForReleasedReviewers(ctx context.Context) error {
	store, ok := s.store.(releasedReviewStore)
	if !ok || s.providerHostGone == nil {
		return nil
	}
	reviewIDs, err := store.ListReleasedReviewsWithOpenTurns(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, reviewID := range reviewIDs {
		errs = append(errs, s.lookForReleasedReviewer(ctx, domain.ReviewConversationOwner(reviewID)))
	}
	return errors.Join(errs...)
}

func (s *Service) lookForReleasedReviewer(ctx context.Context, owner domain.ConversationOwner) error {
	ctx, cancel := context.WithTimeout(ctx, lostAgentSettleLimit)
	defer cancel()
	gate := s.controllerGate(owner)
	if err := gate.lock(ctx); err != nil {
		return errors.Errorf("look for the released reviewer of review %s: %w", owner.ID, err)
	}
	defer gate.unlock()
	if _, err := s.ControllerForOwner(owner); err == nil {
		return nil
	}
	s.settleReviewerIfGone(ctx, owner, providerHostID(StartConfig{Owner: owner}), nil)
	return nil
}
