package report

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// unreturnedLogInterval is how often a batch that still cannot be put back is logged.
const unreturnedLogInterval = 10 * time.Minute

// ErrNotHandedOver marks a failed Submit that left nothing with the recipient.
var ErrNotHandedOver = errors.New("the recipient did not get the reports")

type recipientKeeper interface {
	KeepReportBatchWithRecipient(ctx context.Context, projectID domain.ProjectID, token string) error
	ReturnReportBatchToRecipient(ctx context.Context, projectID domain.ProjectID, token string, at time.Time, lastError string) error
}

// keepIfHandedOver makes every retry of batch go to the same recipient when a
// Submit that failed with err may have reached it: a manager change must not
// send the same reports to two managers. An error means that this could not be
// recorded; the batch is then already put back.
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
	keepErr := keeper.KeepReportBatchWithRecipient(ctx, batch.ProjectID, batch.Token)
	if keepErr == nil {
		return nil
	}
	cause := errors.Join(err, keepErr)
	if c.returnToRecipient(ctx, batch, cause) != nil {
		c.unreturned = append(c.unreturned, unreturnedBatch{batch, cause})
		c.Wake()
	}
	return cause
}

// unreturnedBatch is still claimed because no write that puts it back succeeded.
type unreturnedBatch struct {
	batch PreparedBatch
	cause error
}

func (c *Coordinator) returnToRecipient(ctx context.Context, batch PreparedBatch, cause error) error {
	keeper, ok := c.store.(recipientKeeper)
	if !ok {
		return nil
	}
	return keeper.ReturnReportBatchToRecipient(context.WithoutCancel(ctx), batch.ProjectID, batch.Token, c.now().UTC().Add(c.backoffDelay(batch)), cause.Error())
}

func (c *Coordinator) returnUnreturned(ctx context.Context) error {
	for len(c.unreturned) > 0 {
		if err := c.returnToRecipient(ctx, c.unreturned[0].batch, c.unreturned[0].cause); err != nil {
			c.logUnreturned(ctx, err)
			return err
		}
		c.unreturned = c.unreturned[1:]
		c.unreturnedLogged = time.Time{}
	}
	return nil
}

func (c *Coordinator) logUnreturned(ctx context.Context, err error) {
	now := c.now()
	if now.Sub(c.unreturnedLogged) < unreturnedLogInterval {
		return
	}
	c.unreturnedLogged = now
	first := c.unreturned[0]
	c.log.WarnContext(ctx, "worker reports cannot be put back; due reports wait until this works",
		"project", first.batch.ProjectID, "batch", first.batch.ID, "reports", len(first.batch.Reports),
		"batches", len(c.unreturned), "cause", first.cause, "error", err)
}
