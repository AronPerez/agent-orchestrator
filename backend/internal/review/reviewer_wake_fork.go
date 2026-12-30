package review

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// WakeReviewer starts an idle-stopped reviewer again with its earlier conversation.
// Any other reviewer that is not running stays as it is.
func (e *Engine) WakeReviewer(ctx context.Context, review domain.Review) error {
	if err := e.waitForChatRecovery(ctx); err != nil {
		return err
	}
	return e.restoreRecoverableChatReviewer(ctx, review, true)
}

func sleeps(review domain.Review) bool {
	return review.IdleStoppedAt != nil && review.InterfaceMode == domain.ReviewerInterfaceChat
}
