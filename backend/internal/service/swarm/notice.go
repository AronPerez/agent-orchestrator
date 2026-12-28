package swarm

import (
	"cmp"
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// announce raises the bell's notice for a person's swarm that has just ended.
// The record is saved already, so a failure is only logged.
func (s *Service) announce(ctx context.Context, ended domain.Swarm) {
	// One an agent asked for is that agent's business. A record from before
	// AskedByAgent says so only by its sender.
	if s.notify == nil || ended.AskedByAgent || ended.AskedBySessionID != "" || ended.EndedAt == nil {
		return
	}
	intent := ports.NotificationIntent{
		Type: domain.NotificationSwarmEnded, ProjectID: ended.ProjectID, CreatedAt: *ended.EndedAt,
		SwarmID: ended.ID, SwarmState: ended.State,
		Title: ended.Goal, Body: endingLine(ended),
		// One notice an ending: a retried swarm that ends again is a new one.
		SourceKey: "swarm_ended:" + ended.ID + ":" + ended.EndedAt.UTC().Format(time.RFC3339Nano),
	}
	// A press opens the goal's chat where the app knows no swarm page, so name
	// it while there is one. The record outlives its sessions.
	session, found, err := s.store.GetSession(ctx, ended.RecipientSessionID)
	if err != nil {
		s.log.Warn("swarm notice: read the goal's session", "swarm", ended.ID, "error", err)
	} else if found {
		intent.SessionID = session.ID
	}
	if err := s.notify(ctx, intent); err != nil {
		s.log.Warn("swarm notice not raised", "swarm", ended.ID, "error", err)
	}
}

// endingLine is the one thing that says most about an ending: a file a worker
// made, else why it ended, else the reply. A failure with no plain words says
// nothing more than its state, which the notice shows already.
func endingLine(swarm domain.Swarm) string {
	for _, worker := range swarm.Workers {
		// A reused worker's files may be from its other work.
		if !worker.Reused && len(worker.Files) > 0 {
			return worker.Files[0]
		}
	}
	if swarm.ReasonCode == domain.SwarmReasonGoalSessionDeleted {
		return "Session deleted"
	}
	if swarm.State == domain.SwarmFailed && swarm.Reason != "" {
		return failureLine(swarm)
	}
	return cmp.Or(swarm.Reason, swarm.Result)
}
