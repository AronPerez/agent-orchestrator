package store

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// handOnQueuedReports gives the worker reports a deleted queued message carried
// to the first message the person still has queued, in its hidden block, so they
// reach the agent with it and nothing else has to be sent. With none they go back
// to pending. The notes the message carried go the same way. waiting is the queue
// as it was before the delete. q must be a transaction.
func handOnQueuedReports(ctx context.Context, q *gen.Queries, dropped *droppedNotes, conversationID, turnID string, waiting []gen.SelectQueuedConversationBatchRow, now time.Time) error {
	movedTo, err := moveQueuedReports(ctx, q, conversationID, turnID, []string{turnID}, waiting, now)
	if err != nil {
		return err
	}
	if err := followQueuedNotes(ctx, q, dropped, turnID, movedTo); err != nil || movedTo != "" {
		return err
	}
	return q.RequeueReportsOfUndeliveredTurn(ctx, turnID)
}

// moveQueuedReports is handOnQueuedReports for one of several cancelled messages.
// It returns the message that took them with the rest of the hidden block, or ""
// when turnID carried none, when no message is left to take them, or when turnID
// was being sent already and so is not in waiting.
func moveQueuedReports(ctx context.Context, q *gen.Queries, conversationID, turnID string, cancelled []string, waiting []gen.SelectQueuedConversationBatchRow, now time.Time) (string, error) {
	next := personsNextQueued(waiting, cancelled)
	from := slices.IndexFunc(waiting, func(row gen.SelectQueuedConversationBatchRow) bool { return row.ID == turnID })
	if next == "" || from < 0 {
		return "", nil
	}
	reports, err := q.MoveReportsToTurn(ctx, gen.MoveReportsToTurnParams{ToTurnID: next, FromTurnID: turnID, MovedAt: nullTime(now)})
	if err != nil || len(reports) == 0 {
		return "", err
	}
	message, err := q.SelectQueuedConversationMessage(ctx, gen.SelectQueuedConversationMessageParams{
		ConversationID: conversationID, TurnID: nullableString(next),
	})
	if err != nil {
		return "", errors.Errorf("read queued message %s: %w", next, err)
	}
	// The new revision keeps an editor opened before this from saving over it.
	rows, err := q.UpdateQueuedConversationMessageText(ctx, gen.UpdateQueuedConversationMessageTextParams{
		Text: addHiddenBlock(message.Text, hiddenBlock(waiting[from].Text)), DeliveryContentJson: message.DeliveryContentJson,
		Revision: message.Revision, UpdatedAt: now,
		ConversationID: conversationID, TurnID: nullableString(next),
	})
	if err != nil {
		return "", errors.Errorf("add reports to queued message %s: %w", next, err)
	}
	if rows == 0 {
		return "", errors.Errorf("%w: %s", ErrQueuedTurnNotAvailable, next)
	}
	return next, q.SetReportWatchesFiredTurn(ctx, gen.SetReportWatchesFiredTurnParams{FiredTurnID: next, ReportIds: reports})
}

// The ends of the hidden block a message carries after what was typed.
const (
	hiddenOpen  = "\n\n<ao-worker-reports>"
	hiddenClose = "\n</ao-worker-reports>"
)

// hiddenBlock is what of a deleted message's hidden block moves on. A report
// wake carries nothing else, so all of it is; a mention note stays behind.
func hiddenBlock(text string) string {
	block := text[len(domain.TypedText(text)):]
	if block == "" {
		return hiddenOpen + "\n" + text + hiddenClose
	}
	return strings.Join(slices.DeleteFunc(strings.Split(block, "\n"), domain.IsMentionNote), "\n")
}

// addHiddenBlock adds block to a message, which keeps one hidden block: the chat
// hides only from the last opening.
func addHiddenBlock(text, block string) string {
	if domain.TypedText(text) == text {
		return text + block
	}
	return strings.TrimSuffix(text, hiddenClose) + strings.TrimPrefix(block, hiddenOpen)
}
