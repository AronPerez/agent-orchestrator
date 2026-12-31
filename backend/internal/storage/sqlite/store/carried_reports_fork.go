package store

import (
	"context"
	"slices"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// CarriedReports returns the messages in the chat that carry waiting reports of
// lane already, oldest first: those the agent is known to have, or that wait in the
// queue untouched.
func (s *Store) CarriedReports(ctx context.Context, lane domain.ReportLane) ([]domain.CarriedReports, error) {
	if lane.ProjectID == "" && lane.Target == "" {
		return nil, domain.ErrInvalidReport
	}
	messages, err := s.qr.ListMessagesCarryingPendingReports(ctx, gen.ListMessagesCarryingPendingReportsParams{
		ProjectID: string(lane.ProjectID), TargetSessionID: string(lane.Target),
	})
	if err != nil {
		return nil, errors.Errorf("list messages that carry reports: %w", err)
	}
	var carried []domain.CarriedReports
	for _, message := range messages {
		rows, err := s.qr.ListPendingReportsCarriedByTurn(ctx, gen.ListPendingReportsCarriedByTurnParams{
			ProjectID: string(lane.ProjectID), TargetSessionID: string(lane.Target), TurnID: message.TurnID,
		})
		if err != nil {
			return nil, errors.Errorf("list reports of turn %s: %w", message.TurnID, err)
		}
		if len(rows) == 0 {
			continue
		}
		reports, err := s.reportsWithOutputs(ctx, orderedReportRows(rows))
		if err != nil {
			return nil, err
		}
		carried = append(carried, domain.CarriedReports{
			TurnID: message.TurnID, SessionID: message.HandledBySessionID, ClientMessageID: message.ClientMessageID,
			SavedAt: message.CreatedAt, Reports: reports,
		})
	}
	return carried, nil
}

// AcknowledgeCarriedReports saves as delivered the waiting reports of lane that the
// message of turnID carries, if it still counts for CarriedReports. It returns how
// many there were. A message taken back later gives its reports back like any other.
func (s *Store) AcknowledgeCarriedReports(ctx context.Context, lane domain.ReportLane, turnID string, at time.Time) (int, error) {
	if (lane.ProjectID == "" && lane.Target == "") || turnID == "" || at.IsZero() {
		return 0, domain.ErrInvalidReport
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var ids []string
	err := s.inTx(ctx, "acknowledge carried reports", func(q *gen.Queries) error {
		messages, err := q.ListMessagesCarryingPendingReports(ctx, gen.ListMessagesCarryingPendingReportsParams{
			ProjectID: string(lane.ProjectID), TargetSessionID: string(lane.Target),
		})
		if err != nil || !slices.ContainsFunc(messages, func(m gen.ListMessagesCarryingPendingReportsRow) bool { return m.TurnID == turnID }) {
			return err
		}
		ids, err = q.AcknowledgeReportsCarriedByTurn(ctx, gen.AcknowledgeReportsCarriedByTurnParams{
			AcknowledgedAt: nullTime(at), ProjectID: string(lane.ProjectID), TargetSessionID: string(lane.Target), TurnID: turnID,
		})
		if err != nil {
			return err
		}
		return q.SetReportWatchesFiredTurn(ctx, gen.SetReportWatchesFiredTurnParams{FiredTurnID: turnID, ReportIds: ids})
	})
	if err != nil {
		return 0, errors.Errorf("acknowledge reports carried by turn %s: %w", turnID, err)
	}
	return len(ids), nil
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
