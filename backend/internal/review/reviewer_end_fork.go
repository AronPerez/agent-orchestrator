package review

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type reviewChatEnder interface {
	EndReviewChat(ctx context.Context, reviewID string) error
}

var _ reviewChatEnder = (*agentLauncher)(nil)

// endReviewer destroys a reviewer because its worker ends. Unlike any other stop,
// this one gets past an idle stop that the reviewer's host never confirmed.
func (e *Engine) endReviewer(ctx context.Context, handle string) error {
	reviewID, isChat := reviewerChatID(handle)
	if ender, ok := e.launcher.(reviewChatEnder); ok && isChat {
		return ender.EndReviewChat(ctx, reviewID)
	}
	return e.launcher.Destroy(ctx, handle)
}

// archiveReviewChat stops a chat reviewer for good and gives up its chat. A host that
// hangs does not prevent that: the turn stays open and the reviewer is looked for.
func (e *Engine) archiveReviewChat(ctx context.Context, review domain.Review) error {
	err := e.launcher.Destroy(ctx, reviewerChatHandlePrefix+review.ID)
	if err != nil && !errors.Is(err, ports.ErrReviewerNotProvenGone) {
		return errors.Errorf("stop archived reviewer Chat: %w", err)
	}
	return e.store.ReleaseReviewChat(ctx, review.ID, e.clock())
}

func (l *agentLauncher) EndReviewChat(ctx context.Context, reviewID string) error {
	if l.chat == nil {
		return l.Destroy(ctx, reviewerChatHandlePrefix+reviewID)
	}
	return l.chat.EndReviewChat(ctx, reviewID)
}
