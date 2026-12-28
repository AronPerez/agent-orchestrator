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

// unlessPersonStopped runs release, unless a person pressed Stop after turn was
// accepted. A Stop takes the same lock, so one that comes later finds release done.
func (c *Controller) unlessPersonStopped(turn domain.ConversationTurn, release func() error) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	c.mu.Lock()
	stopped := !c.personStopped.Before(turn.RequestedAt) || slices.ContainsFunc(c.queueStops, func(s *queueStop) bool {
		return s.by == domain.QueueStoppedByPerson && !s.cutoff.Before(turn.RequestedAt)
	})
	c.mu.Unlock()
	if stopped {
		return nil
	}
	return release()
}

// sendStoppedReports lets the reports an earlier Stop put back follow turn, the
// message id was just sent.
func (s *Service) sendStoppedReports(ctx context.Context, id domain.SessionID, turn domain.ConversationTurn) {
	release := func() error { return s.reports.SendStopped(context.WithoutCancel(ctx), id) }
	var err error
	if controller, missing := s.Controller(id); missing == nil {
		err = controller.unlessPersonStopped(turn, release)
	} else {
		err = release() // Nothing runs that could be stopped.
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
