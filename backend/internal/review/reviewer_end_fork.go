package review

import "context"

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

func (l *agentLauncher) EndReviewChat(ctx context.Context, reviewID string) error {
	if l.chat == nil {
		return l.Destroy(ctx, reviewerChatHandlePrefix+reviewID)
	}
	return l.chat.EndReviewChat(ctx, reviewID)
}
