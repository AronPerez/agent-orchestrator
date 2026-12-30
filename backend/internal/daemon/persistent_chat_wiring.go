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

func retirePersistentChatHosts(ctx context.Context, dataDir string, store persistentChatSessionStore, appRunID string, log *slog.Logger) error {
	return persistenthost.RetireOrphanHosts(ctx, dataDir, persistentHostProtection(store, appRunID, false), log)
}

func reconcilePersistentChatHosts(ctx context.Context, dataDir string, store persistentChatSessionStore, appRunID string, log *slog.Logger) error {
	return persistenthost.Reconcile(ctx, dataDir, persistentHostProtection(store, appRunID, true), log)
}

func persistentHostProtection(store persistentChatSessionStore, appRunID string, keepDurableOwner bool) func(context.Context, string) (bool, error) {
	return func(ctx context.Context, key string) (bool, error) {
		session, exists, err := store.GetSession(ctx, domain.SessionID(key))
		if err != nil {
			return false, err
		}
		if exists {
			liveChat := !session.IsTerminated && session.HibernatedAt == nil && domain.NormalizeSessionMode(session.Mode) == domain.SessionModeChat
			return keepDurableOwner || liveChat, nil
		}
		if id, ok := strings.CutPrefix(key, "review-"); ok {
			review, exists, err := store.GetReviewByID(ctx, id)
			recoverableChat := review.InterfaceMode == domain.ReviewerInterfaceChat && review.ProviderConversationID != ""
			return exists && !review.IsArchived && (keepDurableOwner || recoverableChat), err
		}
		return strings.HasPrefix(key, "btw-") && (appRunID == "" || strings.HasPrefix(key, "btw-"+appRunID+"-")), nil
	}
}
