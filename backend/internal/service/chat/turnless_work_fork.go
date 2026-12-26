package chat

import (
	"context"
	"encoding/json"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// adoptTurnlessWork covers a daemon that stopped while an agent worked with no
// turn, or before it had recorded that such work ended. The session still reads
// active, or a request waits for an answer, and no turn is left whose end would
// change that or finish the work's messages, so the conversation watches for the
// end again.
func (s *Service) adoptTurnlessWork(ctx context.Context, c *Controller, rows ConversationRows) {
	adopter, ok := c.conv.(ports.ChatTurnlessWorkAdopter)
	if !ok || s.sessions == nil {
		return
	}
	rec, found, err := s.sessions.GetSession(ctx, c.sessionID)
	if err != nil {
		s.log.Error("chat start: read the session's activity after reconnect", "session", c.sessionID, "error", err)
		return
	}
	if !found {
		return
	}
	work := ports.ChatTurnlessWork{Running: runningTurnlessTools(rows), Messages: openTurnlessMessages(rows)}
	switch rec.Activity.State {
	case domain.ActivityActive:
	case domain.ActivityWaitingInput:
		if len(work.Messages) == 0 {
			return
		}
		// A failed turn or a needed sign-in waits too, and has no request to keep
		// the end of this work from ending that wait.
		if pending, err := s.store.HasPendingConversationInteractions(ctx, c.conversation.ID); err != nil || !pending {
			if err != nil {
				s.log.Error("chat start: read pending requests after reconnect", "session", c.sessionID, "error", err)
			}
			return
		}
	default:
		return
	}
	adopter.AdoptTurnlessWork(work)
}

// openTurnlessMessages lists the messages an agent wrote outside any turn that
// have no recorded end.
func openTurnlessMessages(rows ConversationRows) []ports.ChatOpenMessage {
	var open []ports.ChatOpenMessage
	for _, message := range rows.Messages {
		if message.TurnID == "" && message.Role == domain.MessageRoleAssistant && message.Streaming && message.ProviderItemID != "" {
			open = append(open, ports.ChatOpenMessage{ProviderItemID: message.ProviderItemID, Text: message.Text})
		}
	}
	return open
}

// runningTurnlessTools lists the commands and tools an agent has running outside
// any turn. A subagent's are left out: they end on the subagent's own clock. So
// is one from before the last turn, which ended the work it belonged to.
func runningTurnlessTools(rows ConversationRows) []ports.ChatRunningItem {
	var lastTurn time.Time
	for _, turn := range rows.Turns {
		if turn.StartedAt != nil && turn.StartedAt.After(lastTurn) {
			lastTurn = *turn.StartedAt
		}
	}
	var running []ports.ChatRunningItem
	for _, activity := range rows.Activities {
		if activity.CreatedAt.Before(lastTurn) {
			continue
		}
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
		running = append(running, ports.ChatRunningItem{ProviderItemID: activity.ProviderItemID, StartedAt: activity.CreatedAt})
	}
	return running
}
