package chat

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// stopDetachedReviewer stops a reviewer the service has no connection to and
// closes what it left open. Its agent may have died, or still run on its own
// host. Without proof that the agent is gone, its work stays open.
func (s *Service) stopDetachedReviewer(ctx context.Context, owner domain.ConversationOwner) error {
	host := providerHostID(StartConfig{Owner: owner})
	var stopErr error
	if s.stopProviderHost != nil {
		stopErr = s.stopProviderHost(ctx, host)
	}
	if s.settleReviewerIfGone(ctx, owner, host, stopErr) {
		return nil
	}
	return errors.Join(ports.ErrReviewerNotProvenGone, stopErr)
}

// canProveReviewerGone reports that controller's reviewer outlives its connection on
// a host that can be stopped without one, and whose end can be proven.
func (s *Service) canProveReviewerGone(controller *Controller) bool {
	preserver, ok := controller.conv.(ports.ChatProviderPreserver)
	return ok && preserver.PreservesProviderOnClose() && s.stopProviderHost != nil && s.providerHostGone != nil
}

// stopConnectedReviewer saves what the reviewer already sent and lets go of the
// connection before it stops the host: a stop over the connection ends the turn
// whether or not the agent has ended. The reviewer is looked for even when the
// connection does not end in time.
func (s *Service) stopConnectedReviewer(ctx context.Context, owner domain.ConversationOwner, controller *Controller) error {
	drainCtx, stopDraining := context.WithTimeout(ctx, stopDrainPerChat)
	closeErr := controller.closeDrained(ctx, drainCtx)
	stopDraining()
	// The connection is gone, so the host must hear of the stop even if the request ended.
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	stopErr := s.stopDetachedReviewer(stopCtx, owner)
	select {
	case <-controller.stopped:
		return stopErr
	default:
		return closeErr
	}
}

// awaitLostReviewer looks for proof that the reviewer behind c's dropped
// connection is gone, and then closes what it left open. A reviewer that started
// or reconnected in the meantime is left alone.
func (s *Service) awaitLostReviewer(c *Controller) {
	owner := c.owner()
	host := providerHostID(StartConfig{Owner: owner})
	if !s.awaitProof(host, s.reviewerHostGone) && s.undelivered.closing.Load() {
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
func (s *Service) settleReviewerIfGone(ctx context.Context, owner domain.ConversationOwner, host domain.SessionID, stopErr error) (proven bool) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lostAgentSettleLimit)
	defer cancel()
	proven = s.reviewerGone(host, stopErr)
	if !proven {
		log := s.log.With("review", owner.ID)
		if stopErr != nil {
			log = log.With("error", stopErr)
		}
		log.Warn("reviewer not proven gone; its open work stays")
		if s.providerHostGone == nil {
			return proven
		}
	}
	conversationID, generation, err := s.reviewerChat(ctx, owner.ID)
	if err != nil {
		s.log.Error("look for a lost reviewer", "review", owner.ID, "error", err)
		return proven
	}
	if conversationID == "" {
		return proven
	}
	if proven {
		_, err = s.store.CleanupOwnedReviewControllerWork(ctx, owner.ID, conversationID, generation, s.now())
		if err == nil {
			return proven
		}
		s.log.Error("close the work of a gone reviewer", "review", owner.ID, "error", err)
	}
	s.keepLookingForReviewer(owner, host, generation, proven)
	return proven
}

// reviewerGone also takes the proof of the stop that returned stopErr.
func (s *Service) reviewerGone(host domain.SessionID, stopErr error) bool {
	if s.reviewerHostGone(host) {
		return true
	}
	return stopErr != nil && s.onlyHostExited != nil && s.onlyHostExited(stopErr)
}

// reviewerHostGone reports proof that nothing of a reviewer runs. A killed host
// blocks another agent until the computer restarts, but its own has ended.
func (s *Service) reviewerHostGone(host domain.SessionID) bool {
	return (s.providerHostGone != nil && s.providerHostGone(host)) || (s.killedWithAgent != nil && s.killedWithAgent(host))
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
