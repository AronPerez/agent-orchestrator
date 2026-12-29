package report

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

type carriedReportStore interface {
	AcknowledgeCarriedReports(ctx context.Context, lane domain.ReportLane, at time.Time) ([]domain.CarriedReports, error)
}

type toldEventSource interface {
	ToldEvents(ctx context.Context, turnID string, savedAt time.Time) ([]DueEvent, error)
}

// toldEvents are the due events of a saved message that were marked before the
// service quit. They are no longer due, but the message's key has them in it.
func (c *Coordinator) toldEvents(ctx context.Context, message domain.CarriedReports) []DueEvent {
	source, ok := c.events.(toldEventSource)
	if !ok {
		return nil
	}
	events, err := source.ToldEvents(ctx, message.TurnID, message.SavedAt)
	if err != nil {
		return nil
	}
	return events
}

// settleCarried counts waiting reports of lane as delivered when a message in the
// chat carries them already: the service quit, or the send failed, between saving
// the message and saving that. It runs before every claim, which would send them
// in a second message. carried says that there were any, and told that one of the
// messages is this wake, for trigger with idempotencyKey. c.mu must be held.
func (c *Coordinator) settleCarried(ctx context.Context, lane domain.ReportLane, trigger WakeTrigger, idempotencyKey string) (carried, told bool, err error) {
	store, ok := c.store.(carriedReportStore)
	if !ok {
		return false, false, nil
	}
	messages, err := store.AcknowledgeCarriedReports(ctx, lane, c.now().UTC())
	if err != nil || len(messages) == 0 {
		return false, false, err
	}
	delete(c.earlyHold, lane)
	for _, message := range messages {
		c.describeSessions(ctx, message.Reports)
		if c.settleWake(ctx, lane, message, trigger, idempotencyKey) {
			told = true
		}
	}
	return true, told, nil
}

// settleWake does for a wake that is in the chat already what follows its
// delivery: the timers it told are not told again, and it is recorded. The key it
// was saved with says what was in it, so a message that a person typed, or a wake
// that is not known by its key, is left as it is. It reports whether trigger was in it.
func (c *Coordinator) settleWake(ctx context.Context, lane domain.ReportLane, message domain.CarriedReports, trigger WakeTrigger, idempotencyKey string) bool {
	batch := PreparedBatch{
		ProjectID: lane.ProjectID, Target: lane.Target, ID: message.Reports[0].DeliveryBatchID,
		Reports: message.Reports, FollowUps: c.firedFollowUps(ctx, message.Reports),
	}
	told := c.toldEvents(ctx, message)
	due := append(c.dueEvents(ctx, lane, message.SavedAt), told...)
	for _, events := range [][]DueEvent{due, told} {
		_, keys := withDueEvents(events, "")
		keys = append(keys, batch.IdempotencyKey())
		inMessage := trigger.Text != "" && deliveryKey(append(keys, idempotencyKey)...) == message.ClientMessageID
		if !inMessage && deliveryKey(keys...) != message.ClientMessageID {
			continue
		}
		commitDueEvents(ctx, events, message.TurnID)
		if !inMessage {
			target, found, err := c.store.GetSession(ctx, message.SessionID)
			kind, wakes := wakeKind(lane, batch, target)
			if err != nil || !found || !wakes {
				return false
			}
			trigger = WakeTrigger{Kind: kind}
		}
		wake, composed := c.composeWake(ctx, WakeInput{ProjectID: lane.ProjectID, Trigger: trigger, Batch: batch, Events: events, DeliveryID: message.ClientMessageID})
		c.wakeDelivered(ctx, wake, composed, message.SessionID, message.TurnID)
		return inMessage
	}
	return false
}
