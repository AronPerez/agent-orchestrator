package daemon

import (
	"context"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
)

func joinUserMessageNotes(hooks ...chatsvc.OrchestratorUserMessage) chatsvc.OrchestratorUserMessage {
	return func(ctx context.Context, orchestrator domain.SessionRecord) (string, func(string)) {
		var notes []string
		accepted := make([]func(string), 0, len(hooks))
		for _, hook := range hooks {
			note, done := hook(ctx, orchestrator)
			if note != "" {
				notes = append(notes, note)
			}
			accepted = append(accepted, done)
		}
		return strings.Join(notes, "\n\n"), func(turnID string) {
			for _, done := range accepted {
				done(turnID)
			}
		}
	}
}
