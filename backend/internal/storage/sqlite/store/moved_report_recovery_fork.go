package store

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// An hour gives a restarted move time to finish; after that a report may be repeated but not lost.
const movedReportHold = time.Hour

// RecoverReportClaims requeues restart claims except recent moves with a matching queued turn.
func (s *Store) RecoverReportClaims(ctx context.Context, started time.Time, hasTurn func(domain.SessionID, string) bool) (int64, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var count int64
	err := s.inTx(ctx, "recover report claims", func(q *gen.Queries) error {
		claims, err := q.ListMovedReportClaimsForRecovery(ctx)
		if err != nil {
			return err
		}
		protected := []string{""}
		for _, claim := range claims {
			if claim.MovePending && claim.ClaimedAt.Valid && claim.ClaimedAt.Time.After(started.Add(-movedReportHold)) &&
				claim.ClaimedAt.Time.Before(started) && claim.DeliveredTurnID != "" && hasTurn(domain.SessionID(strings.TrimPrefix(claim.ClaimToken, "moved:")), claim.DeliveredTurnID) {
				protected = append(protected, claim.ID)
			}
		}
		count, err = q.RequeueClaimsExceptMovedReports(ctx, protected)
		return err
	})
	return count, err
}

// ExpireRecoveredMovedReports releases expired restart claims and returns the next expiry.
func (s *Store) ExpireRecoveredMovedReports(ctx context.Context, started, now time.Time) (time.Time, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var next time.Time
	err := s.inTx(ctx, "expire recovered moved reports", func(q *gen.Queries) error {
		if _, err := q.ExpireRecoveredMovedReports(ctx, gen.ExpireRecoveredMovedReportsParams{ServiceStartedAt: nullTime(started), ExpiredAt: nullTime(now.Add(-movedReportHold))}); err != nil {
			return err
		}
		claimed, err := q.NextRecoveredMovedReport(ctx, nullTime(started))
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if claimed.Valid {
			next = claimed.Time.Add(movedReportHold)
		}
		return nil
	})
	return next, err
}
