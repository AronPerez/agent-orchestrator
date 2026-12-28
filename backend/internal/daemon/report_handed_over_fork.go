package daemon

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// chatLacks reports that a chat has no message under idempotencyKey, so a send
// that failed left nothing there. It is false for a terminal, which cannot say.
func (d reportSemanticDelivery) chatLacks(ctx context.Context, id domain.SessionID, idempotencyKey string) bool {
	chat, ok := d.delivered.(interface {
		TurnForClientMessage(context.Context, domain.SessionID, string) (string, bool, error)
	})
	if !ok || d.store == nil {
		return false
	}
	ctx = context.WithoutCancel(ctx)
	rec, found, err := d.store.GetSession(ctx, id)
	if err != nil || !found || domain.NormalizeSessionMode(rec.Mode) != domain.SessionModeChat {
		return false
	}
	_, recorded, err := chat.TurnForClientMessage(ctx, id, idempotencyKey)
	return err == nil && !recorded
}
