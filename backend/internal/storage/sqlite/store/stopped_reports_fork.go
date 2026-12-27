package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// returnStoppedReports gives back the worker reports of the queued messages a
// stop cancelled. The first message the person still has queued takes them.
// With none they go back to pending, and by decides whether they are due.
// waiting is the queue as it was before the stop. q must be a transaction.
func (s *Store) returnStoppedReports(ctx context.Context, q *gen.Queries, conversationID string, by domain.QueueStop, cancelled []string, waiting []gen.SelectQueuedConversationBatchRow, now time.Time) error {
	conversation, err := q.SelectConversationByID(ctx, conversationID)
	if err != nil {
		return errors.Errorf("read conversation %s: %w", conversationID, err)
	}
	if conversation.CurrentSessionID == nil {
		return nil // Only a session is sent reports.
	}
	session := *conversation.CurrentSessionID
	if by == domain.QueueStoppedByPerson && personsNextQueued(waiting, cancelled) == "" {
		// What an earlier Stop put back may be due since, with no message left to follow.
		if _, err := q.RescheduleStoppedReports(ctx, gen.RescheduleStoppedReportsParams{
			AvailableAt: domain.ReportHeldUntil, TargetSessionID: string(session), StoppedReason: nullString(domain.ReportHeldStopped),
		}); err != nil {
			return errors.Errorf("hold stopped reports of %s: %w", session, err)
		}
	}
	var returned []gen.Report
	for _, turnID := range cancelled {
		moved, err := moveQueuedReports(ctx, q, conversationID, turnID, cancelled, waiting, now)
		if err != nil {
			return errors.Errorf("hand on the reports of turn %s: %w", turnID, err)
		}
		if moved {
			continue
		}
		reports, err := q.RequeueReportsOfStoppedTurn(ctx, gen.RequeueReportsOfStoppedTurnParams{
			TurnID: turnID, WithSubagents: by == domain.QueueStoppedForSwitch,
		})
		if err != nil {
			return errors.Errorf("requeue reports of turn %s: %w", turnID, err)
		}
		returned = append(returned, reports...)
	}
	if len(returned) == 0 {
		return nil
	}
	if by == domain.QueueStoppedByPerson {
		return holdStoppedReports(ctx, q, session, cancelled[0], returned)
	}
	if s.onUndelivered != nil {
		s.onUndelivered(session, now)
	}
	return nil
}

// holdStoppedReports keeps reports from being due, in one batch with those an
// earlier Stop left, so that the next message takes all of them.
func holdStoppedReports(ctx context.Context, q *gen.Queries, session domain.SessionID, turnID string, reports []gen.Report) error {
	ids := make([]string, len(reports))
	lane := domain.ReportLane{ProjectID: domain.ProjectID(reports[0].ProjectID)}
	for i, report := range reports {
		ids[i] = report.ID
		if report.TargetSessionID == string(session) {
			lane.Target = session
		}
	}
	batchID := domain.ReportBatchStoppedPrefix + turnID
	if err := q.HoldStoppedReports(ctx, gen.HoldStoppedReportsParams{
		UserStartedReason: nullString(domain.ReportReasonUserStarted), StoppedReason: nullString(domain.ReportHeldStopped),
		AvailableAt: domain.ReportHeldUntil, SessionID: string(session), DeliveryBatchID: batchID, Ids: ids,
	}); err != nil {
		return errors.Errorf("hold reports of stopped turn %s: %w", turnID, err)
	}
	return assignStoppedReports(ctx, q, lane, batchID)
}

func assignStoppedReports(ctx context.Context, q *gen.Queries, lane domain.ReportLane, batchID string) error {
	err := q.AssignStoppedReportsToBatch(ctx, gen.AssignStoppedReportsToBatchParams{
		DeliveryBatchID: batchID, ProjectID: string(lane.ProjectID), TargetSessionID: string(lane.Target),
		StoppedPrefix: domain.ReportBatchStoppedPrefix,
	})
	if err != nil {
		return errors.Errorf("add stopped reports to batch %s: %w", batchID, err)
	}
	return nil
}

// reportBatchToClaim picks the batch a claim takes: that of the earliest report,
// or "" for a new one named after firstID. Stopped reports join a new batch
// rather than go out alone while others wait.
func reportBatchToClaim(ctx context.Context, q *gen.Queries, lane domain.ReportLane, earliest gen.Report) (firstID, batchID string, err error) {
	if !strings.HasPrefix(earliest.DeliveryBatchID, domain.ReportBatchStoppedPrefix) {
		return earliest.ID, earliest.DeliveryBatchID, nil
	}
	firstID, err = q.FirstUnbatchedPendingReport(ctx, gen.FirstUnbatchedPendingReportParams{
		ProjectID: string(lane.ProjectID), TargetSessionID: string(lane.Target),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return earliest.ID, earliest.DeliveryBatchID, nil
	}
	return firstID, "", err
}

// MakeStoppedReportsDue lets the reports for target that a person's Stop put
// back be delivered from at on. It returns how many there are.
func (s *Store) MakeStoppedReportsDue(ctx context.Context, target domain.SessionID, at time.Time) (int, error) {
	if target == "" || at.IsZero() {
		return 0, domain.ErrInvalidReport
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := s.qw.RescheduleStoppedReports(ctx, gen.RescheduleStoppedReportsParams{
		AvailableAt: at, TargetSessionID: string(target), StoppedReason: nullString(domain.ReportHeldStopped),
	})
	if err != nil {
		return 0, errors.Errorf("make stopped reports for %s due: %w", target, err)
	}
	return int(n), nil
}

// personsNextQueued is the first message of the person's in waiting that is not
// in cancelled, or "". An automated message is drawn as it is stored, hidden
// block and all, so it takes no reports.
func personsNextQueued(waiting []gen.SelectQueuedConversationBatchRow, cancelled []string) string {
	for _, row := range waiting {
		if row.Origin == domain.MessageOriginHuman && row.SenderSessionID == "" && !slices.Contains(cancelled, row.ID) {
			return row.ID
		}
	}
	return ""
}
