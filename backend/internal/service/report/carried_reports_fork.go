package report

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

type carriedReportStore interface {
	CarriedReports(ctx context.Context, lane domain.ReportLane) ([]domain.CarriedReports, error)
	AcknowledgeCarriedReports(ctx context.Context, lane domain.ReportLane, turnID string, at time.Time) (int, error)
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
	messages, err := store.CarriedReports(ctx, lane)
	if err != nil {
		return false, false, err
	}
	for _, message := range messages {
		c.describeSessions(ctx, message.Reports)
		saved := c.savedWake(ctx, lane, message, trigger, idempotencyKey)
		// In the order of a delivery: timers that are marked are known to be of this
		// message when the service quits before its reports are saved, not the reverse.
		commitDueEvents(ctx, saved.events, message.TurnID)
		n, err := store.AcknowledgeCarriedReports(ctx, lane, message.TurnID, c.now().UTC())
		if err != nil {
			return carried, told, err
		}
		if n == 0 {
			continue // Taken back meanwhile, so the reports still have to be sent.
		}
		delete(c.earlyHold, lane)
		c.recordSavedWake(ctx, lane, message, saved, trigger)
		carried, told = true, told || saved.told
	}
	return carried, told, nil
}

// savedWake is what a message in the chat is known to be by its key.
type savedWake struct {
	batch  PreparedBatch
	events []DueEvent
	known  bool // A wake of Orchestrator's. One a person typed is not.
	told   bool // It has the trigger in it that is delivered now.
}

// savedWake finds what the message was saved with: its key says which timers and
// which trigger were in it.
func (c *Coordinator) savedWake(ctx context.Context, lane domain.ReportLane, message domain.CarriedReports, trigger WakeTrigger, idempotencyKey string) savedWake {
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
		if inMessage || deliveryKey(keys...) == message.ClientMessageID {
			return savedWake{batch: batch, events: events, known: true, told: inMessage}
		}
	}
	return savedWake{}
}

// recordSavedWake records a wake that is in the chat already as delivered.
func (c *Coordinator) recordSavedWake(ctx context.Context, lane domain.ReportLane, message domain.CarriedReports, saved savedWake, trigger WakeTrigger) {
	if !saved.known {
		return
	}
	if !saved.told {
		target, found, err := c.store.GetSession(ctx, message.SessionID)
		kind, wakes := wakeKind(lane, saved.batch, target)
		if err != nil || !found || !wakes {
			return
		}
		trigger = WakeTrigger{Kind: kind}
	}
	wake, composed := c.composeWake(ctx, WakeInput{ProjectID: lane.ProjectID, Trigger: trigger, Batch: saved.batch, Events: saved.events, DeliveryID: message.ClientMessageID})
	c.wakeDelivered(ctx, wake, composed, message.SessionID, message.TurnID)
}
