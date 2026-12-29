package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// LastPromptedTurnHoldsQueue reports whether the last turn to end on the active
// branch lineage, of those that carried a prompt, did anything but complete: it
// failed, was interrupted, or was recovered with no known outcome.
func (s *Store) LastPromptedTurnHoldsQueue(ctx context.Context, conversationID string) (bool, error) {
	state, err := s.conversationReader(ctx).SelectLastEndedPromptedTurnState(ctx, conversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, errors.Errorf("select last ended turn of %s: %w", conversationID, err)
	}
	return state != domain.TurnStateCompleted, nil
}

// MessagesHeldSince lists the messages that were left in the queue by a turn that
// ended, at or after since, with anything but completion. A usage limit is not
// such an end: it holds the queue by itself.
func (s *Store) MessagesHeldSince(ctx context.Context, conversationID string, since time.Time) ([]domain.QueuedTurn, error) {
	q := s.conversationReader(ctx)
	ended, err := q.ListPromptedTurnsNotCompletedSince(ctx, gen.ListPromptedTurnsNotCompletedSinceParams{
		ConversationID: conversationID, Since: nullTime(since),
	})
	if err != nil {
		return nil, errors.Errorf("list turns of %s not completed: %w", conversationID, err)
	}
	var held []domain.QueuedTurn
	for _, turn := range ended {
		if turnToDomain(turn).UsageLimit != nil {
			continue
		}
		rows, err := q.ListMessagesQueuedAt(ctx, gen.ListMessagesQueuedAtParams{ConversationID: conversationID, At: turn.CompletedAt.Time})
		if err != nil {
			return nil, errors.Errorf("list messages of %s queued behind %s: %w", conversationID, turn.ID, err)
		}
		for _, row := range rows {
			held = append(held, domain.QueuedTurn{
				TurnID: row.ID, Text: row.Text, Origin: row.Origin,
				SenderSessionID: row.SenderSessionID, AuthoredByUser: row.AuthoredByUser != 0,
			})
		}
	}
	return held, nil
}

// HoldReportBatch defers a claimed batch as DeferReportBatch does, and marks it
// with domain.ReportBatchHeldMark for good.
func (s *Store) HoldReportBatch(ctx context.Context, projectID domain.ProjectID, token string, at time.Time, lastError string) (int, error) {
	if token == "" || at.IsZero() {
		return 0, domain.ErrInvalidReport
	}
	return s.putBackReports(ctx, "hold project report batch", func(q *gen.Queries) (int, error) {
		n, err := q.HoldReportBatch(ctx, gen.HoldReportBatchParams{
			ProjectID: string(projectID), ClaimToken: token, AvailableAt: at, LastError: lastError, Mark: domain.ReportBatchHeldMark,
		})
		return int(n), err
	})
}
