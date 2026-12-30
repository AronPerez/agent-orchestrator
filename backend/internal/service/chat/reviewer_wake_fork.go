package chat

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// SetReviewerWakeCallback connects an idle-stopped reviewer to the review engine's
// resume. It is installed after both services have been constructed.
func (s *Service) SetReviewerWakeCallback(wake func(context.Context, domain.Review) error) {
	s.wakeMu.Lock()
	s.wakeReviewer = wake
	s.wakeMu.Unlock()
}

// SendForOwner sends a user message to an owner-specific chat controller. A person's
// message first starts an idle-stopped reviewer again. The review engine's own messages
// do not: it sends them while it holds the lock that a start needs.
func (s *Service) SendForOwner(ctx context.Context, owner domain.ConversationOwner, msg ports.ChatUserMessage) (domain.ConversationTurn, error) {
	wakes := 0
	if owner.Kind == domain.ConversationOwnerReview && msg.Origin == domain.MessageOriginHuman {
		// Until it has the message, a woken reviewer can be stopped as idle again.
		wakes = 2
	}
	for {
		turn, err := s.sendForOwner(ctx, owner, msg)
		if wakes == 0 || (!errors.Is(err, ErrNoController) && !errors.Is(err, ErrControllerHandoff)) {
			return turn, err
		}
		wakes--
		if err := s.wakeIdleReviewer(ctx, owner); err != nil {
			return domain.ConversationTurn{}, errors.Errorf("%w: start the idle reviewer again: %w", ports.ErrChatResumeFailed, err)
		}
	}
}

func (s *Service) wakeIdleReviewer(ctx context.Context, owner domain.ConversationOwner) error {
	if err := s.finishUnconfirmedIdleStop(ctx, owner); err != nil {
		return err
	}
	store, ok := s.store.(reviewerConversationStore)
	s.wakeMu.Lock()
	wake := s.wakeReviewer
	s.wakeMu.Unlock()
	if !ok || wake == nil {
		return nil
	}
	review, found, err := store.GetReviewByID(ctx, owner.ID)
	if err != nil || !found || review.IdleStoppedAt == nil {
		return err
	}
	wakeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), chatWakeLimit)
	defer cancel()
	return wake(wakeCtx, review)
}

func (s *Service) finishUnconfirmedIdleStop(ctx context.Context, owner domain.ConversationOwner) error {
	gate := s.controllerGate(owner)
	if err := gate.lock(ctx); err != nil {
		return err
	}
	defer gate.unlock()
	controller, err := s.ControllerForOwner(owner)
	if err != nil || controller.idleReviewStop == nil {
		return nil
	}
	return s.finishIdleReviewerStop(ctx, owner, controller)
}
