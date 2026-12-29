package chat

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// allowedToolRows lists the rows of the tools that a live agent still runs because
// the user allowed them after the turn that announced them. That turn is over, but
// its end is not the tool's, so a restart must not close these rows. Without a live
// agent there are no rows to read, a chat that is not at work has none running, and
// a tool allowed before this agent process started ended with an earlier one.
func (s *Service) allowedToolRows(ctx context.Context, conv ports.ChatConversation, owner domain.ConversationOwner, session domain.SessionID, liveRows ConversationRows) []string {
	allowed := allowedTurnlessTools(liveRows)
	if len(allowed) == 0 || owner.Kind != domain.ConversationOwnerSession || s.sessions == nil {
		return nil
	}
	rec, found, err := s.sessions.GetSession(ctx, session)
	if err != nil {
		s.log.Error("chat start: read the session's activity before closing old rows", "session", session, "error", err)
		return nil
	}
	if !found || (rec.Activity.State != domain.ActivityActive && rec.Activity.State != domain.ActivityWaitingInput) {
		return nil
	}
	var agentStarted time.Time
	if agent, ok := conv.(ports.ChatAgentStartReporter); ok {
		agentStarted = agent.AgentStartedAt()
	}
	running := make(map[string]bool, len(allowed))
	for _, tool := range allowed {
		running[tool.ProviderItemID] = !tool.StartedAt.Before(agentStarted)
	}
	var rows []string
	for _, activity := range liveRows.Activities {
		if activity.Status == domain.ActivityStatusRunning && running[activity.ProviderItemID] {
			rows = append(rows, activity.ID)
		}
	}
	return rows
}
