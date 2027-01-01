package daemon

import (
	"context"
	"log/slog"
)

// recoverReviewerChats brings back the reviewers a previous service left in their
// chats, and then looks for those it had already given up.
func recoverReviewerChats(
	ctx context.Context,
	reviews interface{ RecoverChatReviewers(context.Context) error },
	chats interface{ LookForReleasedReviewers(context.Context) error },
	log *slog.Logger,
) {
	if err := reviews.RecoverChatReviewers(ctx); err != nil {
		log.Warn("reviewer chat recovery deferred", "err", err)
	}
	if err := chats.LookForReleasedReviewers(ctx); err != nil {
		log.Warn("look for released reviewers", "err", err)
	}
}
