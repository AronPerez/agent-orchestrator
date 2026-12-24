package chat

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type settledTurnStore interface {
	LatestSettledTurnState(context.Context, string) (domain.TurnState, error)
}

// resumeAfterLiveReconnect picks up what a daemon that stopped between a turn's
// end and the next drain left to do on an idle agent: nothing else starts those
// waiting messages. sentDuring says a message was sent during the turn that has
// just ended.
func (s *Service) resumeAfterLiveReconnect(ctx context.Context, c *Controller, sentDuring bool) {
	if c.busy() {
		return
	}
	if c.reconnectReleasesQueue(ctx, sentDuring) && !s.otherWriterHasChat(ctx, c) {
		// The drain refreshes a stale endpoint first, then sends.
		c.triggerDrain()
		return
	}
	// Refreshes a stale endpoint without sending anything.
	c.tryTriggerEndpointRefresh()
}

// watchUnrecordedTurn covers a turn the chat host reports running at a live
// reconnect. The daemon before this one may have read its start and never saved
// it: its end then matches no turn AO holds and drains nothing, so ask again when
// it ends. Call before c.start.
func (s *Service) watchUnrecordedTurn(c *Controller) {
	if agent, ok := c.conv.(ports.ChatLiveTurnReporter); ok && agent.LiveTurnActive() {
		c.onUnrecordedTurnCompleted = func(sentDuring bool) { s.resumeAfterLiveReconnect(c.bgCtx, c, sentDuring) }
	}
}

// inUnrecordedTurn reports that the agent is still in the turn watchUnrecordedTurn
// saw. busy does not know of it, and a message sent now would join that turn, so
// nothing is sent until it ends.
func (c *Controller) inUnrecordedTurn() bool {
	if c.onUnrecordedTurnCompleted == nil {
		return false
	}
	agent, ok := c.conv.(ports.ChatLiveTurnReporter)
	return ok && agent.LiveTurnActive()
}

// reconnectReleasesQueue reports that messages wait and nothing holds them. Only
// a completed turn releases them, as when one ends: a failed or stopped turn
// leaves them held, and stores no hold to say so.
func (c *Controller) reconnectReleasesQueue(ctx context.Context, sentDuring bool) bool {
	// With nothing waiting, a drain would only keep a Send that has to reload
	// the chat from stopping the agent.
	if _, err := c.store.NextQueuedTurn(ctx, c.conversation.ID); err != nil {
		if !errors.Is(err, domain.ErrNoQueuedTurn) {
			c.log.Error("chat start: read waiting messages after reconnect", "session", c.sessionID, "error", err)
		}
		return false
	}
	if agent, ok := c.conv.(ports.ChatLiveTurnReporter); ok && agent.LiveTurnActive() {
		return false
	}
	// A message sent during that turn releases a hold, as one sent during a
	// recorded turn does.
	if sentDuring {
		return true
	}
	store, ok := c.store.(settledTurnStore)
	if !ok {
		return false
	}
	state, err := store.LatestSettledTurnState(ctx, c.conversation.ID)
	if err != nil {
		c.log.Error("chat start: read the last turn after reconnect", "session", c.sessionID, "error", err)
		return false
	}
	return state == "" || state == domain.TurnStateCompleted
}

// otherWriterHasChat reports that another process has the chat open or wrote to
// it, which the kept agent has not read. It only reads: the next Send refuses or
// reloads.
func (s *Service) otherWriterHasChat(ctx context.Context, c *Controller) bool {
	if s.otherWriter == nil || s.sessions == nil {
		return false
	}
	rec, found, err := s.sessions.GetSession(ctx, c.sessionID)
	if err != nil || !found {
		c.log.Error("chat start: read the session after reconnect", "session", c.sessionID, "found", found, "error", err)
		return true
	}
	if rec.IsTerminated {
		return false
	}
	_, open, wrote := s.askOtherWriter(ctx, rec)
	return open || wrote
}

// askOtherWriter asks whether another process has the chat open or wrote turns
// the live controller has not read. It also returns that controller's state,
// empty when there is none. The caller has checked that s.otherWriter is set.
func (s *Service) askOtherWriter(ctx context.Context, rec domain.SessionRecord) (state ports.ChatControllerState, open, wrote bool) {
	var controller *Controller
	if rec.HibernatedAt == nil {
		if live, err := s.Controller(rec.ID); err == nil {
			controller, state = live, live.State()
		}
	}
	// With no live controller the time stays zero: the next start reads the
	// whole chat. A reconnected one has no start time of its own.
	var since time.Time
	if state == ports.ChatControllerReady || state == ports.ChatControllerBusy {
		since = controller.started
		if since.IsZero() {
			since = rec.CreatedAt
		}
	}
	open, wrote = s.otherWriter(ctx, rec, since)
	return state, open, wrote
}
