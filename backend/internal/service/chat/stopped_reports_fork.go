package chat

import (
	"context"
	"slices"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// stoppedBy is who the stops that wait for one turn to end count as: a person,
// if any of them is, since they want nothing started.
func stoppedBy(stops []*queueStop) domain.QueueStop {
	if slices.ContainsFunc(stops, func(s *queueStop) bool { return s.by == domain.QueueStoppedByPerson }) {
		return domain.QueueStoppedByPerson
	}
	return stops[0].by
}

func (c *Controller) notePersonStop(by domain.QueueStop, cutoff time.Time) {
	if by != domain.QueueStoppedByPerson {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if cutoff.After(c.personStopped) {
		c.personStopped = cutoff
	}
}

// stopFollower is a message that the reports a Stop puts back may follow.
type stopFollower struct {
	turnID  string
	release func() error
}

// unlessPersonStopped runs release, unless a person pressed Stop after turn was
// accepted. A Stop takes the same lock, so one that comes later finds release done.
// A Stop that came before turn may still wait for the running turn to end, and
// puts reports back only then: release runs once more after that.
func (c *Controller) unlessPersonStopped(turn domain.ConversationTurn, release func() error) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	c.mu.Lock()
	lastStop, stopping := c.personStopped, false
	for _, stop := range c.queueStops {
		if stop.by != domain.QueueStoppedByPerson {
			continue
		}
		stopping = true
		if stop.cutoff.After(lastStop) {
			lastStop = stop.cutoff
		}
	}
	stopped := !lastStop.Before(turn.RequestedAt)
	if stopping && !stopped {
		c.stopFollowers = append(c.stopFollowers, stopFollower{turnID: turn.ID, release: release})
	}
	c.mu.Unlock()
	if stopped {
		return nil
	}
	return release()
}

// releaseToStopFollowers lets the reports a Stop has just put back follow a
// message sent since, if one still waits. The caller holds sendMu.
func (c *Controller) releaseToStopFollowers(ctx context.Context) {
	c.mu.Lock()
	followers := c.stopFollowers
	c.stopFollowers = nil
	c.mu.Unlock()
	for _, follower := range followers {
		turn, err := c.store.TurnByID(ctx, follower.turnID)
		if err == nil && turn.State != domain.TurnStateQueued {
			continue // Deleted, or stopped as well.
		}
		if err == nil {
			err = follower.release()
		}
		if err == nil {
			return
		}
		c.log.Error("chat: send the reports of a stopped message", "session", c.sessionID, "error", err)
	}
}

// sendStoppedReports lets the reports an earlier Stop put back follow turn, the
// message id was just sent.
func (s *Service) sendStoppedReports(ctx context.Context, id domain.SessionID, turn domain.ConversationTurn) {
	release := func() error { return s.reports.SendStopped(context.WithoutCancel(ctx), id, turn.ID) }
	queue := s.agentlessQueue(id)
	queue.mu.Lock()
	stopped := !queue.personStopped.Before(turn.RequestedAt)
	controller, _ := s.Controller(id)
	running := s.agentRuns(id)
	var err error
	if !stopped && !running {
		err = release() // A Stop with no agent running takes the same lock.
	}
	queue.mu.Unlock()
	if !stopped && running {
		err = controller.unlessPersonStopped(turn, release)
	}
	if err != nil {
		s.log.Error("chat send: send the reports of a stopped message", "session", id, "error", err)
	}
}

// followPersonsRelay is sendStoppedReports for a message AO carried, if a person
// wrote it. A session or an agent token that says so does not count.
func (s *Service) followPersonsRelay(ctx context.Context, id domain.SessionID, msg ports.ChatUserMessage, turn domain.ConversationTurn) {
	if turn.ID == "" || !domain.UserSentMessage(normalizeOrigin(msg.Origin), msg.SenderSessionID, msg.AuthoredByUser) {
		return
	}
	switch access.CallerFrom(ctx).Kind {
	case access.CallerSession, access.CallerToken:
		return
	}
	s.sendStoppedReports(ctx, id, turn)
}
