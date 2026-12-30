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
	// Hibernate preserves native ACP history. StopForOwner's explicit
	// termination can close the provider's native session.
	if err := hibernator.Hibernate(); err != nil {
		return errors.Errorf("hibernate reviewer provider: %w", err)
	}
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	select {
	case <-controller.stopped:
	case <-finishCtx.Done():
		return errors.Errorf("confirm reviewer controller stopped: %w", finishCtx.Err())
	}
	s.mu.Lock()
	if current := s.ownerControllers[owner]; current == nil || current == controller {
		delete(s.ownerControllers, owner)
		delete(s.startConfigs, owner)
	}
	s.mu.Unlock()

	now := s.now()
	cleared, err := store.ClearStoppedReviewerHandle(finishCtx, review, now)
	if err != nil || !cleared {
		return err
	}
	if chatSettledAt.After(runSettledAt) {
		runSettledAt = chatSettledAt
	}
	s.log.InfoContext(finishCtx, "stopped idle reviewer", "review", review.ID, "idleFor", now.Sub(runSettledAt))
	return nil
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
	if err != nil || !found || current.IsArchived ||
		current.InterfaceMode != domain.ReviewerInterfaceChat ||
		current.ControllerGeneration != review.ControllerGeneration ||
		current.ProviderConversationID != review.ProviderConversationID ||
		current.ReviewerHandleID != review.ReviewerHandleID || current.ReviewerLaunchID != review.ReviewerLaunchID {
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
