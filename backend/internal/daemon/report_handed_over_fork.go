package daemon

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

// nothingHandedOver reports that the send that failed with sendErr left nothing
// with the session: a chat has no message under idempotencyKey, or a terminal
// refused before anything was typed.
func (d reportSemanticDelivery) nothingHandedOver(ctx context.Context, id domain.SessionID, idempotencyKey string, sendErr error) bool {
	if d.store == nil {
		return false
	}
	ctx = context.WithoutCancel(ctx)
	rec, found, err := d.store.GetSession(ctx, id)
	if err != nil || !found {
		return false
	}
	if domain.NormalizeSessionMode(rec.Mode) != domain.SessionModeChat {
		return refusedBeforeTyping(sendErr)
	}
	chat, ok := d.delivered.(interface {
		TurnForClientMessage(context.Context, domain.SessionID, string) (string, bool, error)
	})
	if !ok {
		return false
	}
	_, recorded, err := chat.TurnForClientMessage(ctx, id, idempotencyKey)
	return err == nil && !recorded
}

// refusedBeforeTyping leaves out ErrTerminated, which a terminal send can also
// return after the text was typed.
func refusedBeforeTyping(err error) bool {
	return !errors.Is(err, sessionmanager.ErrDeliveryUnconfirmed) &&
		(errors.Is(err, sessionmanager.ErrAwaitingDecision) ||
			errors.Is(err, sessionmanager.ErrStartupPending) ||
			errors.Is(err, sessionmanager.ErrOperationInProgress))
}
