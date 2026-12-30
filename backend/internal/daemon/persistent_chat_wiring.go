package daemon

import (
	"context"
	"log/slog"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

type persistentChatSessionStore interface {
	GetSession(context.Context, domain.SessionID) (domain.SessionRecord, bool, error)
	GetReviewByID(context.Context, string) (domain.Review, bool, error)
}

func reconcilePersistentChatHosts(ctx context.Context, dataDir string, store persistentChatSessionStore, appRunID string, log *slog.Logger) error {
	return persistenthost.Reconcile(ctx, dataDir, persistentHostProtection(store, appRunID), log)
}

func persistentHostProtection(store persistentChatSessionStore, appRunID string) func(context.Context, string) (bool, error) {
	return func(ctx context.Context, key string) (bool, error) {
		_, exists, err := store.GetSession(ctx, domain.SessionID(key))
		if err != nil || exists {
			return exists, err
		}
		if id, ok := strings.CutPrefix(key, "review-"); ok {
			review, exists, err := store.GetReviewByID(ctx, id)
			return exists && !review.IsArchived, err
		}
		return strings.HasPrefix(key, "btw-") && (appRunID == "" || strings.HasPrefix(key, "btw-"+appRunID+"-")), nil
	}
}
