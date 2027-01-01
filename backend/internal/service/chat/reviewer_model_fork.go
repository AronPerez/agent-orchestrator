package chat

import (
	"context"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// SetReviewChatModel moves a reviewer's chat to another model and effort, as the
// menus on its page do, and returns the ones it had. A turn that runs keeps its own.
func (s *Service) SetReviewChatModel(ctx context.Context, reviewID string, choice domain.AgentConfig) (domain.AgentConfig, error) {
	owner := domain.ReviewConversationOwner(reviewID)
	controller, err := s.ControllerForOwner(owner)
	if err != nil {
		return domain.AgentConfig{}, err
	}
	if err := controller.settingsGate.lock(ctx); err != nil {
		return domain.AgentConfig{}, err
	}
	defer controller.settingsGate.unlock()
	settings := controller.Settings()
	previous := domain.AgentConfig{Model: settings.Model, Effort: settings.ReasoningEffort}
	settings.Model, settings.ReasoningEffort = strings.TrimSpace(choice.Model), strings.TrimSpace(choice.Effort)
	_, err = s.setTurnSettingsLocked(ctx, controller, owner, settings)
	return previous, err
}
