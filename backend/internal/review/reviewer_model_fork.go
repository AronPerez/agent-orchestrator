package review

import (
	"context"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// servingReviewer returns the model and effort a reviewer works with, and false when
// they are not known. A Chat keeps its own, which can change after its launch.
func (e *Engine) servingReviewer(ctx context.Context, runs []domain.ReviewRun, harness domain.ReviewerHarness, review domain.Review) (domain.ReviewRun, bool, error) {
	if review.InterfaceMode == domain.ReviewerInterfaceChat && review.ProviderConversationID != "" {
		conversation, err := e.store.ConversationForReview(ctx, review.ID)
		if err == nil {
			return domain.ReviewRun{
				ReviewerModel:  strings.TrimSpace(conversation.Settings.Model),
				ReviewerEffort: strings.TrimSpace(conversation.Settings.ReasoningEffort),
			}, true, nil
		}
		if !errors.Is(err, domain.ErrNoConversation) {
			return domain.ReviewRun{}, false, errors.Errorf("read the reviewer's model: %w", err)
		}
	}
	serving, known := launchedReviewer(runs, harness, review.ReviewerLaunchID)
	return serving, known, nil
}

// keepUnsavedChoices fills in what is not saved with what the Chat has: a running
// Chat cannot be told to go back to its agent's default. An effort goes with its model.
func keepUnsavedChoices(config domain.AgentConfig, serving domain.ReviewRun) domain.AgentConfig {
	if reviewerModel(config) == "" {
		config.Model = serving.ReviewerModel
	}
	if strings.TrimSpace(config.Effort) == "" && reviewerModel(config) == serving.ReviewerModel {
		config.Effort = serving.ReviewerEffort
	}
	return config
}

// sendReviewChat sends a pass to a Chat reviewer. A new model or effort is set only
// now, so that a pass cancelled until here changes nothing. It is taken back when the
// pass is refused, or the agent would refuse a person's next message there too.
func (l *agentLauncher) sendReviewChat(ctx context.Context, spec LaunchSpec, reviewID, message string) error {
	if ok, err := spec.stillLaunching(ctx); err != nil || !ok {
		return err
	}
	if !spec.ChangesChatModel {
		return l.chat.SendReviewChat(ctx, reviewID, message, spec.BatchID)
	}
	previous, err := l.chat.SetReviewChatModel(ctx, reviewID, spec.AgentConfig)
	if err != nil {
		return errors.Errorf("set the reviewer's model: %w", err)
	}
	if err := l.chat.SendReviewChat(ctx, reviewID, message, spec.BatchID); err != nil {
		_, undoErr := l.chat.SetReviewChatModel(context.WithoutCancel(ctx), reviewID, previous)
		return errors.Join(err, undoErr)
	}
	return nil
}
