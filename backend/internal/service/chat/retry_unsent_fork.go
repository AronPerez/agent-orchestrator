package chat

import (
	"context"
	"slices"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
)

// provablyUnsent lists those of the failed turns whose message the agent provably never
// got and that nothing but a retry brings: worker reports a message gave back go with
// another one, and a note about an undelivered message is written again. Retry and the
// button that offers it both ask here.
func provablyUnsent(ctx context.Context, store Store, turnIDs ...string) ([]string, error) {
	messages, err := store.NeverSentMessages(ctx, turnIDs)
	if err != nil {
		return nil, err
	}
	var unsent, withReports []string
	for _, message := range messages {
		if strings.HasPrefix(message.ClientMessageID, domain.UndeliveredNoticePrefix) {
			continue
		}
		unsent = append(unsent, message.TurnID)
		if carriesReports(message.Text) {
			withReports = append(withReports, message.TurnID)
		}
	}
	if len(withReports) == 0 {
		return unsent, nil
	}
	gaveBack, err := store.TurnsThatGaveReportsBack(ctx, withReports)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(unsent, func(turnID string) bool { return slices.Contains(gaveBack, turnID) }), nil
}

// markNeverSent sets NeverSent on a snapshot's turns, with one read for all of them.
func (s *Service) markNeverSent(ctx context.Context, turns []domain.ConversationTurn) error {
	var unconfirmed []string
	for _, turn := range turns {
		if turn.State == domain.TurnStateFailed && turn.ProviderTurnID == "" {
			unconfirmed = append(unconfirmed, turn.ID)
		}
	}
	if len(unconfirmed) == 0 {
		return nil
	}
	unsent, err := provablyUnsent(ctx, s.store, unconfirmed...)
	for i := range turns {
		turns[i].NeverSent = slices.Contains(unsent, turns[i].ID)
	}
	return err
}

// carriesReports says whether worker reports are in a message, below what a person
// typed or as all of a wake.
func carriesReports(text string) bool {
	block := hiddenBlock(text)
	if block == "" {
		block = reportsvc.AppendNoteToUserMessage("", strings.Trim(text, "\n"))
	}
	return reportsvc.WithoutReports(block) != block
}

// heardRetry is heardEdit for a retry, which repeats the notes of its message too.
func (s *Service) heardRetry(ctx context.Context, id domain.SessionID, originalID string, retry domain.ConversationTurn) {
	record, found, err := s.sessions.GetSession(ctx, id)
	if err != nil || !found {
		return
	}
	if prompt, err := s.store.RetryPrompt(ctx, retry.ConversationID, originalID); err == nil {
		s.heardEdit(ctx, record, originalID, prompt.Text, EditMessageResult{Turn: retry})
	}
}
