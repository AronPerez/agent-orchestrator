package decision

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// arrivedTimeout bounds saying that an answer arrived once its delivery is recorded.
const arrivedTimeout = 5 * time.Second

// sayArrived says that a session has the person's answer or dismissal, once it is
// recorded as delivered, dated from when the project's chat first kept it.
func (d *Deliverer) sayArrived(ctx context.Context, call domain.DecisionCall, payload domain.DecisionDeliveredPayload) {
	// An overrule is not an answer.
	if d.arrived == nil || payload.Status != domain.DecisionDeliveredSent || call.StandingKind == domain.DecisionKindOverruled {
		return
	}
	// The record means no more delivery attempts: a stop or the attempt's deadline must not lose this.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), arrivedTimeout)
	defer cancel()
	at := d.now().UTC()
	conversation, err := d.store.ProjectConversation(ctx, call.Raised.ProjectID)
	if err == nil {
		message, found, readErr := d.store.ConversationMessageByClientID(ctx, conversation.ID, chatDeliveryIDPrefix+payload.ForEntry)
		if found {
			at = message.CreatedAt
		}
		err = readErr
	}
	// A project without a chat has no kept copy to date it from.
	if err != nil && !errors.Is(err, domain.ErrNoConversation) {
		d.logFailure(call.ID, "read when the answer arrived", err)
		return
	}
	d.arrived(ctx, payload.SessionID, at)
}
