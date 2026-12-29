package store

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// AcknowledgeCarriedReports saves as delivered the waiting reports of lane that a
// message in the chat carries already, when the agent is known to have that message
// or it waits in the queue untouched. It returns those messages, oldest first. A
// message taken back later gives its reports back like any other.
func (s *Store) AcknowledgeCarriedReports(ctx context.Context, lane domain.ReportLane, at time.Time) ([]domain.CarriedReports, error) {
	if (lane.ProjectID == "" && lane.Target == "") || at.IsZero() {
		return nil, domain.ErrInvalidReport
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var carried []domain.CarriedReports
	var rows [][]gen.Report
	err := s.inTx(ctx, "acknowledge carried reports", func(q *gen.Queries) error {
		messages, err := q.ListMessagesCarryingPendingReports(ctx, gen.ListMessagesCarryingPendingReportsParams{
			ProjectID: string(lane.ProjectID), TargetSessionID: string(lane.Target),
		})
		if err != nil {
			return err
		}
		for _, message := range messages {
			reports, err := q.AcknowledgeReportsCarriedByTurn(ctx, gen.AcknowledgeReportsCarriedByTurnParams{
				AcknowledgedAt: nullTime(at), ProjectID: string(lane.ProjectID), TargetSessionID: string(lane.Target), TurnID: message.TurnID,
			})
			if err != nil {
				return err
			}
			if len(reports) == 0 {
				continue
			}
			ids := make([]string, len(reports))
			for i, report := range reports {
				ids[i] = report.ID
			}
			if err := q.SetReportWatchesFiredTurn(ctx, gen.SetReportWatchesFiredTurnParams{FiredTurnID: message.TurnID, ReportIds: ids}); err != nil {
				return err
			}
			carried = append(carried, domain.CarriedReports{
				TurnID: message.TurnID, SessionID: message.HandledBySessionID, ClientMessageID: message.ClientMessageID, SavedAt: message.CreatedAt,
			})
			rows = append(rows, orderedReportRows(reports))
		}
		return nil
	})
	if err != nil {
		return nil, errors.Errorf("acknowledge carried reports: %w", err)
	}
	for i := range carried {
		if carried[i].Reports, err = s.reportsWithOutputs(ctx, rows[i]); err != nil {
			return nil, err
		}
	}
	return carried, nil
}

// FollowUpsToldInTurn returns the follow-ups marked as told in a turn whose message
// was saved at savedAt. The watches that a report fired are not among them.
func (s *Store) FollowUpsToldInTurn(ctx context.Context, turnID string, savedAt time.Time) ([]domain.OrchestratorFollowUp, error) {
	rows, err := s.qr.ListFollowUpsToldInTurn(ctx, gen.ListFollowUpsToldInTurnParams{TurnID: turnID, SavedAt: nullTime(savedAt.UTC())})
	if err != nil {
		return nil, errors.Errorf("list follow-ups told in turn %s: %w", turnID, err)
	}
	return followUpsFromGen(rows), nil
}
