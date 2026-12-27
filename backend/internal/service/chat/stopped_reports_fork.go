package chat

import (
	"context"
	"slices"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// stoppedBy is who the stops that wait for one turn to end count as: a person,
// if any of them is, since they want nothing started.
func stoppedBy(stops []*queueStop) domain.QueueStop {
	if slices.ContainsFunc(stops, func(s *queueStop) bool { return s.by == domain.QueueStoppedByPerson }) {
		return domain.QueueStoppedByPerson
	}
	return stops[0].by
}

// sendStoppedReports lets the reports an earlier Stop put back follow the
// message id was just sent.
func (s *Service) sendStoppedReports(ctx context.Context, id domain.SessionID) {
	if err := s.reports.SendStopped(context.WithoutCancel(ctx), id); err != nil {
		s.log.Error("chat send: send the reports of a stopped message", "session", id, "error", err)
	}
}
