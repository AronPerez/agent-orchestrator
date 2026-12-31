package chat

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// EndReviewChat stops a reviewer because its worker ends. StopForOwner fails for as
// long as an idle stop is unconfirmed, and the worker could never end. The idle stop
// has closed the connection, so the reviewer is stopped like any other without one.
func (s *Service) EndReviewChat(ctx context.Context, reviewID string) error {
	owner := domain.ReviewConversationOwner(reviewID)
	if err := s.dropUnconfirmedIdleStop(ctx, owner); err != nil {
		return err
	}
	return s.StopForOwner(ctx, owner)
}

func (s *Service) dropUnconfirmedIdleStop(ctx context.Context, owner domain.ConversationOwner) error {
	gate := s.controllerGate(owner)
	if err := gate.lock(ctx); err != nil {
		return err
	}
	defer gate.unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if controller := s.ownerControllers[owner]; controller != nil && controller.idleReviewStop != nil {
		delete(s.ownerControllers, owner)
	}
	return nil
}
