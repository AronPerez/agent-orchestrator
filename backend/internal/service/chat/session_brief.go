package chat

import (
	"context"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// attributeBrief records which session wrote a worker's opening brief. A caller
// this daemon does not know leaves the brief as it is.
func (s *Service) attributeBrief(ctx context.Context, msg ports.ChatUserMessage) ports.ChatUserMessage {
	if from := ports.RemoteBriefSender(ctx); from.Name != "" && msg.SpawnOpeningPrompt {
		msg.SenderSessionID, msg.SenderProjectID = "", ""
		msg.SenderDisplayName, msg.SenderHost = from.Name, from.Host
		// Still the user's task, like a brief from a session here.
		msg.AuthoredByUser = true
		return s.markBrief(msg)
	}
	sender := ports.BriefSender(ctx)
	if sender == "" || !msg.SpawnOpeningPrompt || s.sessions == nil {
		return msg
	}
	record, found, err := s.sessions.GetSession(ctx, sender)
	if err != nil || !found {
		return msg
	}
	msg.SenderSessionID = string(sender)
	msg.SenderProjectID = string(record.ProjectID)
	msg.SenderDisplayName = strings.TrimSpace(record.DisplayName)
	return s.markBrief(msg)
}

func (s *Service) markBrief(msg ports.ChatUserMessage) ports.ChatUserMessage {
	if msg.ClientMessageID == "" {
		msg.ClientMessageID = domain.SessionBriefClientIDPrefix + s.newID()
	}
	return msg
}

// briefAsDelivered is a session brief as the agent gets it: the task itself,
// with nothing saying which session sent it.
func briefAsDelivered(msg ports.ChatUserMessage) ports.ChatUserMessage {
	if domain.IsSessionBrief(msg.ClientMessageID) {
		msg.SenderSessionID, msg.SenderProjectID, msg.SenderDisplayName = "", "", ""
		msg.SenderHost = domain.SenderHost{}
	}
	return msg
}
