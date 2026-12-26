package chat

import (
	"context"
	"encoding/json"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// adoptTurnlessWork covers a daemon that stopped while an agent worked with no
// turn, or before it had recorded that such work ended. The session still reads
// active, and no turn is left whose end would change that, so the conversation
// watches for the end again.
func (s *Service) adoptTurnlessWork(ctx context.Context, c *Controller, activities []domain.ConversationActivity) {
	adopter, ok := c.conv.(ports.ChatTurnlessWorkAdopter)
	if !ok || s.sessions == nil {
		return
	}
	rec, found, err := s.sessions.GetSession(ctx, c.sessionID)
	if err != nil {
		s.log.Error("chat start: read the session's activity after reconnect", "session", c.sessionID, "error", err)
		return
	}
	if !found || rec.Activity.State != domain.ActivityActive {
		return
	}
	adopter.AdoptTurnlessWork(runningTurnlessTools(activities))
}

// runningTurnlessTools lists the commands and tools an agent has running outside
// any turn. A subagent's are left out: they end on the subagent's own clock.
func runningTurnlessTools(activities []domain.ConversationActivity) []string {
	var ids []string
	for _, activity := range activities {
		if activity.TurnID != "" || activity.Status != domain.ActivityStatusRunning || activity.ProviderItemID == "" {
			continue
		}
		switch activity.Kind {
		case domain.ActivityKindCommand, domain.ActivityKindFileChange, domain.ActivityKindMCPTool:
		default:
			continue
		}
		var detail struct {
			Parent string `json:"parentProviderItemId"`
		}
		if json.Unmarshal(activity.Detail, &detail) == nil && detail.Parent != "" {
			continue
		}
		ids = append(ids, activity.ProviderItemID)
	}
	return ids
}
