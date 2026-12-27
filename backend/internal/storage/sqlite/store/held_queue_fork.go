package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// LastPromptedTurnFailed reports whether the last turn to end on the active
// branch lineage, of those that carried a prompt, failed.
func (s *Store) LastPromptedTurnFailed(ctx context.Context, conversationID string) (bool, error) {
	state, err := s.conversationReader(ctx).SelectLastEndedPromptedTurnState(ctx, conversationID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, errors.Errorf("select last ended turn of %s: %w", conversationID, err)
	}
	return state == domain.TurnStateFailed, nil
}

// HoldReportBatch defers a claimed batch as DeferReportBatch does, and marks it
// with domain.ReportBatchHeldMark for good.
func (s *Store) HoldReportBatch(ctx context.Context, projectID domain.ProjectID, token string, at time.Time, lastError string) (int, error) {
	if token == "" || at.IsZero() {
		return 0, domain.ErrInvalidReport
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := s.qw.HoldReportBatch(ctx, gen.HoldReportBatchParams{
		ProjectID: string(projectID), ClaimToken: token, AvailableAt: at, LastError: lastError, Mark: domain.ReportBatchHeldMark,
	})
	if err != nil {
		return 0, errors.Errorf("hold project report batch: %w", err)
	}
	return int(n), nil
}
