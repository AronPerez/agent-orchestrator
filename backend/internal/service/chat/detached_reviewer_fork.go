package chat

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// stopDetachedReviewer stops a reviewer the service has no connection to and
// closes what it left open. Its agent may have died, or still run on its own
// host. Without proof that the agent is gone, its work stays open. Neither case
// fails the stop of its worker.
func (s *Service) stopDetachedReviewer(ctx context.Context, owner domain.ConversationOwner) {
	host := providerHostID(StartConfig{Owner: owner})
	var stopErr error
	if s.stopProviderHost != nil {
		stopErr = s.stopProviderHost(ctx, host)
	}
	if s.providerHostGone == nil || !s.providerHostGone(host) {
		s.log.Warn("reviewer not proven gone; its open work stays", "review", owner.ID, "error", stopErr)
		return
	}
	if err := s.settleGoneReviewer(ctx, owner.ID); err != nil {
		s.log.Error("close the work of a gone reviewer", "review", owner.ID, "error", err)
	}
}

// settleGoneReviewer closes what a gone reviewer left open, as its own stop does.
func (s *Service) settleGoneReviewer(ctx context.Context, reviewID string) error {
	store, ok := s.store.(reviewerConversationStore)
	if !ok {
		return nil
	}
	review, found, err := store.GetReviewByID(ctx, reviewID)
	if err != nil {
		return errors.Errorf("read review %s: %w", reviewID, err)
	}
	if !found {
		return nil
	}
	conversation, err := store.ConversationForReview(ctx, reviewID)
	if errors.Is(err, domain.ErrNoConversation) {
		return nil
	}
	if err != nil {
		return errors.Errorf("conversation for review %s: %w", reviewID, err)
	}
	_, err = s.store.CleanupOwnedReviewControllerWork(ctx, reviewID, conversation.ID, review.ControllerGeneration, s.now())
	return err
}
