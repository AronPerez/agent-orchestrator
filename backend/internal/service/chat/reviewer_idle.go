package chat

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type reviewerIdleStore interface {
	reviewerConversationStore
	ReviewerTurnSettlement(context.Context, string, string) (time.Time, bool, error)
	ClearStoppedReviewerHandle(context.Context, domain.Review, time.Time) (bool, error)
}

type idleReviewerStop struct {
	review      domain.Review
	settledAt   time.Time
	hostStopped bool
}

// StopIdleReviewChat stops the matching settled controller while preserving its provider history.
func (s *Service) StopIdleReviewChat(ctx context.Context, review domain.Review, cutoff, runSettledAt time.Time) error {
	store, ok := s.store.(reviewerIdleStore)
	if !ok {
		return errors.New("reviewer idle stop store is unavailable")
	}
	owner := domain.ReviewConversationOwner(review.ID)
	gate := s.controllerGate(owner)
	if !gate.tryLock() {
		return nil
	}
	defer gate.unlock()

	controller, err := s.ControllerForOwner(owner)
	if errors.Is(err, ErrNoController) {
		return nil
	}
	if err != nil {
		return err
	}
	if stop := controller.idleReviewStop; stop != nil {
		if !sameReviewChatOwner(stop.review, review) {
			return nil
		}
		return s.finishIdleReviewerStop(ctx, owner, controller)
	}
	if runSettledAt.IsZero() || runSettledAt.After(cutoff) {
		return nil
	}
	hibernator, ok := controller.conv.(ports.ChatProviderHibernator)
	if !ok || controller.Generation() != review.ControllerGeneration ||
		controller.ProviderConversationID() != review.ProviderConversationID ||
		!controller.Capabilities().Has(ports.ChatCapabilityResume) {
		return nil
	}

	chatSettledAt, fenced, err := s.fenceIdleReviewer(ctx, store, controller, hibernator, review, cutoff)
	if err != nil || !fenced {
		return err
	}
	if chatSettledAt.After(runSettledAt) {
		runSettledAt = chatSettledAt
	}
	stop := &idleReviewerStop{review: review, settledAt: runSettledAt}
	controller.idleReviewStop = stop
	// Hibernate preserves native ACP history. StopForOwner's explicit
	// termination can close the provider's native session.
	if err := hibernator.Hibernate(); err != nil {
		return errors.Errorf("hibernate reviewer provider: %w", err)
	}
	stop.hostStopped = true
	return s.finishIdleReviewerStop(ctx, owner, controller)
}

func (s *Service) finishIdleReviewerStop(ctx context.Context, owner domain.ConversationOwner, controller *Controller) error {
	store, ok := s.store.(reviewerIdleStore)
	if !ok {
		return errors.New("reviewer idle stop store is unavailable")
	}
	stop := controller.idleReviewStop
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if !stop.hostStopped {
		current, found, err := store.GetReviewByID(finishCtx, owner.ID)
		if err != nil {
			return err
		}
		if !found || !sameReviewChatOwner(stop.review, current) {
			return errors.New("reviewer ownership changed during idle shutdown")
		}
		host := providerHostID(StartConfig{Owner: owner})
		if s.providerHostGone == nil || !s.providerHostGone(host) {
			if s.stopProviderHost == nil {
				return errors.New("reviewer host shutdown is unconfirmed")
			}
			if err := s.stopProviderHost(finishCtx, host); err != nil {
				return errors.Errorf("confirm idle reviewer host shutdown: %w", err)
			}
		}
		stop.hostStopped = true
	}
	select {
	case <-controller.stopped:
	case <-finishCtx.Done():
		return errors.Errorf("confirm reviewer controller stopped: %w", finishCtx.Err())
	}

	now := s.now()
	cleared, err := store.ClearStoppedReviewerHandle(finishCtx, stop.review, now)
	if err != nil {
		return err
	}
	if !cleared {
		return errors.New("reviewer ownership changed before confirming idle shutdown")
	}
	s.mu.Lock()
	if s.ownerControllers[owner] == controller {
		delete(s.ownerControllers, owner)
		delete(s.startConfigs, owner)
	}
	s.mu.Unlock()
	s.log.InfoContext(finishCtx, "stopped idle reviewer", "review", owner.ID, "idleFor", now.Sub(stop.settledAt))
	return nil
}

func sameReviewChatOwner(expected, current domain.Review) bool {
	return current.ID == expected.ID && !current.IsArchived && current.InterfaceMode == domain.ReviewerInterfaceChat &&
		current.ControllerGeneration == expected.ControllerGeneration && current.ProviderConversationID == expected.ProviderConversationID &&
		current.ReviewerHandleID == expected.ReviewerHandleID && current.ReviewerLaunchID == expected.ReviewerLaunchID
}

func (s *Service) fenceIdleReviewer(
	ctx context.Context, store reviewerIdleStore, controller *Controller, hibernator ports.ChatProviderHibernator,
	review domain.Review, cutoff time.Time,
) (time.Time, bool, error) {
	if !controller.sendMu.TryLock() {
		return time.Time{}, false, nil
	}
	defer controller.sendMu.Unlock()
	controller.mu.Lock()
	busy := reviewerControllerBusy(controller)
	controller.mu.Unlock()
	if busy {
		return time.Time{}, false, nil
	}

	conversationID := controller.conversation.ID
	at, settled, err := store.ReviewerTurnSettlement(ctx, review.ID, conversationID)
	if err != nil || !settled || at.After(cutoff) {
		return time.Time{}, false, err
	}
	if pending, err := s.store.HasPendingConversationInteractions(ctx, conversationID); err != nil || pending {
		return time.Time{}, false, err
	}
	checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ready, err := hibernator.CanHibernate(checkCtx)
	if err != nil || !ready {
		return time.Time{}, false, err
	}
	current, found, err := store.GetReviewByID(ctx, review.ID)
	if err != nil || !found || !sameReviewChatOwner(review, current) {
		return time.Time{}, false, err
	}

	controller.mu.Lock()
	defer controller.mu.Unlock()
	if reviewerControllerBusy(controller) {
		return time.Time{}, false, nil
	}
	controller.handoff = controllerHandoffHibernate
	controller.suppressStoppedActivity = true
	return at, true, nil
}

func reviewerControllerBusy(controller *Controller) bool {
	return controller.state != ports.ChatControllerReady || controller.handoff != controllerHandoffNone ||
		controller.terminating || controller.pendingTurnID != "" || controller.sendingTurnID != "" ||
		controller.dispatchingTurnID != "" || controller.compactionPending || controller.operations != 0
}
