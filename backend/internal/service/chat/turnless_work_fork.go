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
	running := append(runningTurnlessTools(rows), allowedTurnlessTools(rows)...)
	messages, reasoning, newest := openTurnlessText(rows)
	work := ports.ChatTurnlessWork{Running: running, Messages: messages, Reasoning: reasoning}
	openText := !newest.IsZero()
	switch rec.Activity.State {
	case domain.ActivityActive:
	case domain.ActivityWaitingInput:
		if !openText && len(work.Running) == 0 {
			return
		}
		pending, err := s.store.HasPendingConversationInteractions(ctx, c.conversation.ID)
		if err != nil {
			s.log.Error("chat start: read pending requests after reconnect", "session", c.sessionID, "error", err)
			return
		}
		if !pending {
			// A failed turn or a needed sign-in waits too, and has no request to
			// keep the end of this work from ending that wait.
			if !openText {
				return
			}
			work.KeepState = true
			// A turn ends all work from before it.
			work.Over = newest.Before(lastTurnStart(rows))
		}
	case domain.ActivityIdle:
		if !openText {
			return
		}
		// The chat reads as working before such text is stored, and as idle only
		// once that work or a turn has ended, so just its text is left to finish.
		work.KeepState, work.Over = true, true
	default:
		return
	}
	if work.Over {
		work.Running = nil
	}
	adopter.AdoptTurnlessWork(work)
}

// lostWorkFinisher is implemented by stores that can end the text and the tools a
// lost agent process left open outside any turn.
type lostWorkFinisher interface {
	FinishLostTurnlessWork(ctx context.Context, conversationID string, now time.Time) error
}

// finishLostTurnlessWork ends that work once a new process has taken over. Only a
// process that is gone, or that the chat can no longer hear, is ever replaced.
// Best-effort, like settleOrphanedWork.
func (s *Service) finishLostTurnlessWork(ctx context.Context, session domain.SessionID, conversationID string) {
	finisher, ok := s.store.(lostWorkFinisher)
	if !ok {
		return
	}
	if err := finisher.FinishLostTurnlessWork(ctx, conversationID, s.now()); err != nil {
		s.log.Error("chat start: finish the work of the last agent process", "session", session, "conversation", conversationID, "error", err)
	}
}

// openTurnlessText lists the messages and the reasoning an agent wrote outside any
// turn that have no recorded end, and when the newest of them began. Reasoning with
// detail is left out: it is a subagent's, or a tool such as a subagent's launch.
func openTurnlessText(rows ConversationRows) (messages []ports.ChatOpenMessage, reasoning []string, newest time.Time) {
	for _, message := range rows.Messages {
		if message.TurnID == "" && message.Role == domain.MessageRoleAssistant && message.Streaming && message.ProviderItemID != "" {
			messages = append(messages, ports.ChatOpenMessage{ProviderItemID: message.ProviderItemID, Text: message.Text})
			if message.CreatedAt.After(newest) {
				newest = message.CreatedAt
			}
		}
	}
	for _, activity := range rows.Activities {
		if activity.TurnID == "" && activity.Kind == domain.ActivityKindReasoning &&
			activity.Status == domain.ActivityStatusRunning && activity.ProviderItemID != "" && len(activity.Detail) == 0 {
			reasoning = append(reasoning, activity.ProviderItemID)
			if activity.CreatedAt.After(newest) {
				newest = activity.CreatedAt
			}
		}
	}
	return messages, reasoning, newest
}

// runningTurnlessTools lists the commands and tools an agent has running outside
// any turn. A subagent's are left out: they end on the subagent's own clock. So
// is one from before the last turn, which ended the work it belonged to.
func runningTurnlessTools(rows ConversationRows) []ports.ChatRunningItem {
	lastTurn := lastTurnStart(rows)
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

// allowedTurnlessTools lists the tools the user allowed outside any turn whose
// end the agent has not reported. One it has not mentioned since the request counts
// only until the agent writes something, as in the driver. What an earlier turn left
// of it, or an end from before the request, says nothing about this run.
func allowedTurnlessTools(rows ConversationRows) []ports.ChatRunningItem {
	lastTurn := lastTurnStart(rows)
	tools := make(map[string]domain.ConversationActivity)
	var lastText time.Time
	for _, message := range rows.Messages {
		if message.TurnID == "" && message.Role == domain.MessageRoleAssistant && message.UpdatedAt.After(lastText) {
			lastText = message.UpdatedAt
		}
	}
	for _, activity := range rows.Activities {
		if activity.Kind == domain.ActivityKindReasoning && activity.TurnID == "" && activity.UpdatedAt.After(lastText) {
			lastText = activity.UpdatedAt
		}
		if activity.Kind != domain.ActivityKindApproval && activity.ProviderItemID != "" {
			tools[activity.ProviderItemID] = activity
		}
	}
	var allowed []ports.ChatRunningItem
	for _, activity := range rows.Activities {
		if activity.Kind != domain.ActivityKindApproval || activity.Status != domain.ActivityStatusResolved ||
			activity.TurnID != "" || activity.CreatedAt.Before(lastTurn) {
			continue
		}
		item := allowedToolItem(activity.Detail)
		if item == "" {
			continue
		}
		tool, reported := tools[item]
		open := tool.Status == domain.ActivityStatusPending || tool.Status == domain.ActivityStatusRunning
		earlierTurn := tool.TurnID != "" || tool.CreatedAt.Before(lastTurn)
		if (!open || earlierTurn) && tool.UpdatedAt.Before(activity.CreatedAt) {
			reported = false
		}
		ended := reported && !open
		wentOnWithoutIt := !reported && lastText.After(activity.UpdatedAt)
		if ended || wentOnWithoutIt {
			continue
		}
		allowed = append(allowed, ports.ChatRunningItem{ProviderItemID: item, StartedAt: activity.UpdatedAt, Unreported: !reported})
	}
	return allowed
}

// allowedToolItem reads the tool an approval let run; empty for one it did not.
func allowedToolItem(raw []byte) string {
	var detail struct {
		ToolItemID string `json:"toolItemId"`
		Decision   string `json:"decision"`
		Decisions  []struct {
			ID   string                 `json:"id"`
			Kind ports.ChatDecisionKind `json:"kind"`
		} `json:"decisions"`
	}
	if json.Unmarshal(raw, &detail) != nil || detail.Decision == "" {
		return ""
	}
	for _, decision := range detail.Decisions {
		if decision.ID == detail.Decision && decision.Kind.Rejects() {
			return ""
		}
	}
	return detail.ToolItemID
}

func lastTurnStart(rows ConversationRows) time.Time {
	var last time.Time
	for _, turn := range rows.Turns {
		if turn.StartedAt != nil && turn.StartedAt.After(last) {
			last = *turn.StartedAt
		}
	}
	return last
}
