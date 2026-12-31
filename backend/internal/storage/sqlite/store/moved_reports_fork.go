package store

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// SettleMovedReports ends the hold on the reports of from, a queued message that
// a move took. They belong to the message to from then on, and stay given when to
// is from itself. They are owed again when to is empty or has left the queue
// unsent. Reports that went out in between no longer name from and stay as they
// are. So do those of a message that came back to its chat: saving it bound them.
func (s *Store) SettleMovedReports(ctx context.Context, from, to string, now time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.inTx(ctx, "settle moved reports", func(q *gen.Queries) error {
		if to == "" {
			_, err := s.returnReportsOfWithdrawnTurn(ctx, q, from, now)
			return err
		}
		bound, err := bindMovedReports(ctx, q, from, to, now)
		if err != nil || !bound {
			return err
		}
		_, err = s.returnReportsOfWithdrawnTurn(ctx, q, to, now)
		return err
	})
}

// bindMovedReports gives the reports held for from to the message to, and returns
// whether another message got any. q must be a transaction.
func bindMovedReports(ctx context.Context, q *gen.Queries, from, to string, now time.Time) (bool, error) {
	reports, err := q.MoveReportsToTurn(ctx, gen.MoveReportsToTurnParams{ToTurnID: to, FromTurnID: from, MovedAt: nullTime(now)})
	if err != nil || to == from || len(reports) == 0 {
		return false, err
	}
	return true, q.SetReportWatchesFiredTurn(ctx, gen.SetReportWatchesFiredTurnParams{FiredTurnID: to, ReportIds: reports})
}
