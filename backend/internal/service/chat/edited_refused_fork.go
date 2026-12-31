package chat

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
)

// gaveReportsBack also returns the reports left with the message. It is asked under
// sendMu: a refused message has failed a moment before its reports are put back.
func (c *Controller) gaveReportsBack(ctx context.Context, turnID string) (bool, []domain.ReportRecord, error) {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	gave, err := c.store.TurnGaveReportsBack(ctx, turnID)
	if err != nil || !gave {
		return false, nil, err
	}
	left, err := c.store.ReportsLeftWithTurn(ctx, turnID)
	return err == nil, left, err
}

// editWithoutReports is the text of an edit of original, whose reports go with
// another message, except those left with it.
func editWithoutReports(edited, original string, left []domain.ReportRecord) string {
	text := domain.TypedText(edited) + reportsvc.WithoutReports(hiddenBlock(original))
	if len(left) == 0 {
		return text
	}
	return reportsvc.AppendNoteToUserMessage(text, reportsvc.PreparedBatch{Reports: left}.Render())
}

func hiddenBlock(text string) string { return text[len(domain.TypedText(text)):] }

// OrchestratorEditedMessage hears that an edited message was sent to an orchestrator
// again, as the turn turnID and with the notes in hidden. Notes that were owed again
// when the message never arrived now count as told.
type OrchestratorEditedMessage func(ctx context.Context, orchestrator domain.SessionRecord, turnID, hidden string)

// SetOrchestratorEditedMessage installs the hook for messages the user edits.
func (s *Service) SetOrchestratorEditedMessage(hear OrchestratorEditedMessage) {
	s.editedMessage = hear
}

// heardEdit runs that hook for an edit of the turn originalID, unless the agent got
// that message or did not get the edit either.
func (s *Service) heardEdit(ctx context.Context, record domain.SessionRecord, originalID, text string, edited EditMessageResult) {
	if s.editedMessage == nil || record.Kind != domain.KindOrchestrator || edited.Turn.ID == "" || edited.neverSent {
		return
	}
	ctx = context.WithoutCancel(ctx)
	if original, err := s.store.TurnByID(ctx, originalID); err != nil || original.ProviderTurnID != "" {
		return
	}
	s.editedMessage(ctx, record, edited.Turn.ID, hiddenBlock(text))
}
