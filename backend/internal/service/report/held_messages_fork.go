package report

import (
	"context"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// HeldMessages is a Delivery that knows whether the person's messages wait in a
// chat after a failed turn, which reports must not send.
type HeldMessages interface {
	MessagesHeld(context.Context, domain.SessionID) (bool, error)
}

func (c *Coordinator) messagesHeld(ctx context.Context, target domain.SessionRecord) (bool, error) {
	chats, ok := c.delivery.(HeldMessages)
	if !ok || domain.NormalizeSessionMode(target.Mode) != domain.SessionModeChat {
		return false, nil
	}
	return chats.MessagesHeld(ctx, target.ID)
}

// waitIfHeld puts batch off, and reports so, when target holds the person's
// messages or cannot say.
func (c *Coordinator) waitIfHeld(ctx context.Context, batch PreparedBatch, target domain.SessionRecord) (bool, error) {
	held, err := c.messagesHeld(ctx, target)
	if err != nil {
		return true, c.retryLater(ctx, batch, err)
	}
	if held {
		return true, c.waitWithHeldMessages(ctx, batch)
	}
	return false, nil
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
