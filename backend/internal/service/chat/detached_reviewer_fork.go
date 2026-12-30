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
	s.settleReviewerIfGone(ctx, owner, host, stopErr)
}

// awaitLostReviewer looks for proof that the reviewer behind c's dropped
// connection is gone, and then closes what it left open. A reviewer that started
// or reconnected in the meantime is left alone.
func (s *Service) awaitLostReviewer(c *Controller) {
	owner := c.owner()
	host := providerHostID(StartConfig{Owner: owner})
	if !s.awaitProviderHostGone(host) && s.undelivered.closing.Load() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), lostAgentSettleLimit)
	defer cancel()
	gate := s.controllerGate(owner)
	if err := gate.lock(ctx); err != nil {
		s.log.Error("close the work of a lost reviewer", "review", owner.ID, "error", err)
		return
	}
	defer gate.unlock()
	if current, err := s.ControllerForOwner(owner); err == nil && current != c {
		return
	}
	s.settleReviewerIfGone(ctx, owner, host, nil)
}

// settleReviewerIfGone closes a reviewer's open work once its agent and host are
// proven gone, and without that proof keeps looking for it. The caller holds the
// reviewer's gate, so no other can start. A hung host can have used up ctx.
func (s *Service) settleReviewerIfGone(ctx context.Context, owner domain.ConversationOwner, host domain.SessionID, stopErr error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lostAgentSettleLimit)
	defer cancel()
	if !s.reviewerGone(host, stopErr) {
		log := s.log.With("review", owner.ID)
		if stopErr != nil {
			log = log.With("error", stopErr)
		}
		log.Warn("reviewer not proven gone; its open work stays")
		if s.providerHostGone != nil {
			s.keepLookingForReviewer(ctx, owner, host)
		}
		return
	}
	if err := s.settleGoneReviewer(ctx, owner.ID); err != nil {
		s.log.Error("close the work of a gone reviewer", "review", owner.ID, "error", err)
	}
}

// reviewerGone also takes the proof of the stop that returned stopErr. A killed
// host blocks another agent until the computer restarts, but its own has ended.
func (s *Service) reviewerGone(host domain.SessionID, stopErr error) bool {
	if s.providerHostGone != nil && s.providerHostGone(host) {
		return true
	}
	return stopErr != nil && s.onlyHostExited != nil && s.onlyHostExited(stopErr)
}

// settleGoneReviewer closes what a gone reviewer left open, as its own stop does.
func (s *Service) settleGoneReviewer(ctx context.Context, reviewID string) error {
	conversationID, generation, err := s.reviewerChat(ctx, reviewID)
	if err != nil || conversationID == "" {
		return err
	}
	_, err = s.store.CleanupOwnedReviewControllerWork(ctx, reviewID, conversationID, generation, s.now())
	return err
}

// reviewerChat returns a reviewer's conversation and the controller generation
// that owns it, both empty when it has none.
func (s *Service) reviewerChat(ctx context.Context, reviewID string) (conversationID, generation string, err error) {
	store, ok := s.store.(reviewerConversationStore)
	if !ok {
		return "", "", nil
	}
	review, found, err := store.GetReviewByID(ctx, reviewID)
	if err != nil {
		return "", "", errors.Errorf("read review %s: %w", reviewID, err)
	}
	if !found {
		return "", "", nil
	}
	conversation, err := store.ConversationForReview(ctx, reviewID)
	if errors.Is(err, domain.ErrNoConversation) {
		return "", "", nil
	}
	if err != nil {
		return "", "", errors.Errorf("conversation for review %s: %w", reviewID, err)
	}
	return conversation.ID, review.ControllerGeneration, nil
}
