package report

import (
	"context"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// HeldMessages is a Delivery that knows whether the person's messages wait in a
// chat after a failed turn, which reports must not send. For a chat that holds
// some, inChat says that it has the message with deliveryID already.
type HeldMessages interface {
	MessagesHeld(ctx context.Context, id domain.SessionID, deliveryID string) (held, inChat bool, err error)
}

// waitIfHeld puts batch off, and reports so, when target holds the person's
// messages or cannot say. A batch the chat got before a crash does not wait: it
// has only to be acknowledged, or their next message would bring it again.
func (c *Coordinator) waitIfHeld(ctx context.Context, batch PreparedBatch, target domain.SessionRecord, deliveryID string) (waits, inChat bool, err error) {
	chats, ok := c.delivery.(HeldMessages)
	if !ok || domain.NormalizeSessionMode(target.Mode) != domain.SessionModeChat {
		return false, false, nil
	}
	held, inChat, err := chats.MessagesHeld(ctx, target.ID, deliveryID)
	if err != nil {
		return true, false, c.retryLater(ctx, batch, err)
	}
	if held && !inChat {
		return true, false, c.waitWithHeldMessages(ctx, batch)
	}
	return false, inChat, nil
}

// waitWithHeldMessages keeps reports pending while the person's messages wait
// after a failed turn, however long that is: their next message takes the reports
// along, and a later try delivers them once nothing waits.
func (c *Coordinator) waitWithHeldMessages(ctx context.Context, batch PreparedBatch) error {
	_, err := c.store.HoldReportBatch(ctx, batch.ProjectID, batch.Token, c.now().UTC().Add(OrchestratorBusyRetry), ports.ErrMessagesHeld.Error())
	return err
}

func (b PreparedBatch) waitedForPerson() bool {
	return strings.Contains(b.ID, domain.ReportBatchHeldMark)
}
