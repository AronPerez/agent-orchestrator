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
