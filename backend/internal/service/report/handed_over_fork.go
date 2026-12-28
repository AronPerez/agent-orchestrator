package report

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// ErrNotHandedOver marks a failed Submit that left nothing with the recipient.
var ErrNotHandedOver = errors.New("the recipient did not get the reports")

type recipientKeeper interface {
	KeepReportBatchWithRecipient(ctx context.Context, projectID domain.ProjectID, token string) error
}

// keepIfHandedOver makes every retry of batch go to the same recipient when a
// Submit that failed with err may have reached it: a manager change must not
// send the same reports to two managers.
func (c *Coordinator) keepIfHandedOver(ctx context.Context, batch PreparedBatch, err error) error {
	for _, nothing := range []error{ErrNotHandedOver, ErrOrchestratorBusy, ErrReportDeliveryModeUnsupported, ports.ErrMessagesHeld} {
		if errors.Is(err, nothing) {
			return nil
		}
	}
	keeper, ok := c.store.(recipientKeeper)
	if !ok {
		return nil
	}
	return keeper.KeepReportBatchWithRecipient(ctx, batch.ProjectID, batch.Token)
}
