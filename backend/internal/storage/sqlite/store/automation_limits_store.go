package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// SkipAutomationRun ends a run that will not start. A run that repeats the
// previous run's reason is removed, so one row stands for the whole streak.
func (s *Store) SkipAutomationRun(ctx context.Context, id domain.AutomationRunID, reason string, now time.Time) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var rows int64
	err := s.inTx(ctx, "skip automation run", func(q *gen.Queries) error {
		row, err := q.GetAutomationRun(ctx, id)
		if err != nil {
			return err
		}
		repeats, err := repeatsSkip(ctx, q, automationRunFromGen(row), reason)
		if err != nil {
			return err
		}
		if repeats {
			rows, err = q.DeleteAutomationRun(ctx, id)
			return err
		}
		rows, err = q.MarkAutomationRunSkipped(ctx, gen.MarkAutomationRunSkippedParams{
			FinishedAt: timePtrToNullTime(&now), ErrorMessage: nullableString(reason), UpdatedAt: now, ID: id,
		})
		return err
	})
	if err != nil {
		return false, errors.Errorf("skip automation run %s: %w", id, err)
	}
	return rows > 0, nil
}

func repeatsSkip(ctx context.Context, q *gen.Queries, run domain.AutomationRun, reason string) (bool, error) {
	previous, err := q.GetPreviousAutomationRun(ctx, gen.GetPreviousAutomationRunParams{AutomationID: run.AutomationID, ScheduledFor: run.ScheduledFor})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return previous.Status == domain.AutomationRunSkipped && previous.ErrorMessage.String == reason, nil
}

// CountOpenAutomationSessions counts the live sessions this automation's runs
// have started or continued.
func (s *Store) CountOpenAutomationSessions(ctx context.Context, id domain.AutomationID) (int64, error) {
	n, err := s.qr.CountOpenAutomationSessions(ctx, id)
	if err != nil {
		return 0, errors.Errorf("count open automation sessions %s: %w", id, err)
	}
	return n, nil
}

// SessionUsageLimit returns the usage-limit refusal that ended the session's
// newest finished chat turn, or nil.
func (s *Store) SessionUsageLimit(ctx context.Context, id domain.SessionID) (*domain.ConversationUsageLimit, error) {
	row, err := s.qr.GetLatestSettledSessionTurn(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, errors.Errorf("session usage limit %s: %w", id, err)
	}
	if row.State != domain.TurnStateFailed {
		return nil, nil
	}
	limit := domain.ParseConversationUsageLimit(row.ErrorMessage, nullTimeToTimePtr(row.CompletedAt))
	if row.UsageLimitResetsAt.Valid {
		if limit == nil {
			limit = &domain.ConversationUsageLimit{}
		}
		limit.ResetsAt = &row.UsageLimitResetsAt.Time
	}
	return limit, nil
}
