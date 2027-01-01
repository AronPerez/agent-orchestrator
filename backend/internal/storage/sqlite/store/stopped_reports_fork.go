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
// With none they go back to pending, and by decides whether they are due. The
// results of subagents that the stop ends go nowhere. The notes a message carried
// move with its reports or are owed again.
// waiting is the queue as it was before the stop. q must be a transaction.
func (s *Store) returnStoppedReports(ctx context.Context, q *gen.Queries, dropped *droppedNotes, conversationID string, by domain.QueueStop, cancelled []string, waiting []gen.SelectQueuedConversationBatchRow, now time.Time) error {
	conversation, err := q.SelectConversationByID(ctx, conversationID)
	if err != nil {
		return errors.Errorf("read conversation %s: %w", conversationID, err)
	}
	if conversation.CurrentSessionID == nil {
		return nil // Only a session is sent reports.
	}
	session := *conversation.CurrentSessionID
	withSubagents := by == domain.QueueStoppedForSwitch
	followed := personsNextQueued(waiting, cancelled) != ""
	if by == domain.QueueStoppedByPerson && !followed {
		// What an earlier Stop put back may be due since, with no message left to follow.
		if err := holdDueStoppedReports(ctx, q, session); err != nil {
			return err
		}
	}
	var returned []gen.Report
	for _, turnID := range cancelled {
		stay := false
		if !withSubagents {
			// A message is handed on with its text, so one that has such results is
			// not: its other reports are due again and follow by themselves.
			var err error
			if stay, err = q.TurnCarriesSubagentReports(ctx, turnID); err != nil {
				return errors.Errorf("find subagent results of turn %s: %w", turnID, err)
			}
		}
		movedTo := ""
		if !stay {
			var err error
			if movedTo, err = moveQueuedReports(ctx, q, conversationID, turnID, cancelled, waiting, now); err != nil {
				return errors.Errorf("hand on the reports of turn %s: %w", turnID, err)
			}
		}
		if err := followQueuedNotes(ctx, q, dropped, turnID, movedTo); err != nil {
			return err
		}
		if movedTo != "" {
			continue
		}
		reports, err := requeueReportsOfTurn(ctx, q, turnID, withSubagents)
		if err != nil {
			return err
		}
		returned = append(returned, reports...)
	}
	if err := s.moveReadyReports(ctx, q, now); err != nil {
		return err
	}
	if len(returned) == 0 {
		return nil
	}
	if by == domain.QueueStoppedByPerson {
		at := domain.ReportHeldUntil
		if followed {
			at = now
		}
		if err := holdStoppedReports(ctx, q, session, cancelled[0], returned, at); err != nil || !followed {
			return err
		}
	}
	if s.onUndelivered != nil {
		s.onUndelivered(session, now)
	}
	return nil
}

// requeueReportsOfTurn has the reports a message carried pending again. It returns
// those that stay in this chat's lane.
func requeueReportsOfTurn(ctx context.Context, q *gen.Queries, turnID string, withSubagents bool) ([]gen.Report, error) {
	reports, err := q.RequeueReportsOfStoppedTurn(ctx, gen.RequeueReportsOfStoppedTurnParams{
		TurnID: turnID, WithSubagents: withSubagents,
	})
	if err != nil {
		return nil, errors.Errorf("requeue reports of turn %s: %w", turnID, err)
	}
	return slices.DeleteFunc(reports, func(report gen.Report) bool { return report.MovesToSessionID.Valid }), nil
}

// returnReportsOfWithdrawnTurn puts back reports acknowledged for a message that
// has left the queue already: a retry finds the message an earlier try saved,
// whatever became of it. q must be a transaction.
func (s *Store) returnReportsOfWithdrawnTurn(ctx context.Context, q *gen.Queries, turnID string, now time.Time) (bool, error) {
	turn, err := q.SelectWithdrawnTurn(ctx, gen.SelectWithdrawnTurnParams{ID: turnID, NeverDelivered: domain.TurnErrorNeverDelivered})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, errors.Errorf("read turn %s of delivered reports: %w", turnID, err)
	}
	// A stop ended the session's subagents, so their results stay behind.
	returned, err := q.RequeueReportsOfStoppedTurn(ctx, gen.RequeueReportsOfStoppedTurnParams{
		TurnID: turnID, WithSubagents: turn.State != domain.TurnStateInterrupted,
	})
	if err != nil {
		return false, errors.Errorf("requeue reports of withdrawn turn %s: %w", turnID, err)
	}
	if len(returned) > 0 && s.onUndelivered != nil {
		s.onUndelivered(turn.HandledBySessionID, now)
	}
	return true, s.moveReadyReports(ctx, q, now)
}

// holdDueStoppedReports has what an earlier Stop put back wait for the next
// message again, if it was made due to follow one.
func holdDueStoppedReports(ctx context.Context, q *gen.Queries, session domain.SessionID) error {
	if _, err := q.RescheduleStoppedReports(ctx, gen.RescheduleStoppedReportsParams{
		AvailableAt: domain.ReportHeldUntil, TargetSessionID: string(session), StoppedReason: nullString(domain.ReportHeldStopped),
	}); err != nil {
		return errors.Errorf("hold stopped reports of %s: %w", session, err)
	}
	return nil
}

// holdStoppedReports keeps reports from being due before at, in one batch with
// those an earlier Stop left, so that the next message takes all of them. They
// interrupt nothing when they are sent.
func holdStoppedReports(ctx context.Context, q *gen.Queries, session domain.SessionID, turnID string, reports []gen.Report, at time.Time) error {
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
		AvailableAt: at, SessionID: string(session), DeliveryBatchID: batchID, Ids: ids,
	}); err != nil {
		return errors.Errorf("hold reports of stopped turn %s: %w", turnID, err)
	}
	return assignStoppedReports(ctx, q, lane, batchID)
}

func assignStoppedReports(ctx context.Context, q *gen.Queries, lane domain.ReportLane, batchID string) error {
	err := q.AssignStoppedReportsToBatch(ctx, gen.AssignStoppedReportsToBatchParams{
		DeliveryBatchID: batchID, ProjectID: string(lane.ProjectID), TargetSessionID: string(lane.Target),
		StoppedPrefix: domain.ReportBatchStoppedPrefix, SentMark: domain.ReportBatchSentMark,
	})
	if err != nil {
		return errors.Errorf("add stopped reports to batch %s: %w", batchID, err)
	}
	return nil
}

// reportBatchToClaim picks the batch a claim takes: that of the earliest report,
// or "" for a new one named after firstID. Stopped reports join a new batch
// rather than go out alone while others wait, except a batch whose wake may be in
// the chat already. Whatever it is, the batch holds the earliest report: the
// coordinator picks a due one and goes on until none is left.
func reportBatchToClaim(ctx context.Context, q *gen.Queries, lane domain.ReportLane, earliest gen.Report) (firstID, batchID string, err error) {
	if !strings.HasPrefix(earliest.DeliveryBatchID, domain.ReportBatchStoppedPrefix) || strings.Contains(earliest.DeliveryBatchID, domain.ReportBatchSentMark) {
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

// MarkStoppedReportBatchSent records that a wake is about to be submitted with
// the claimed batch, if it is one that a Stop put back.
func (s *Store) MarkStoppedReportBatchSent(ctx context.Context, projectID domain.ProjectID, token string) error {
	if token == "" {
		return domain.ErrInvalidReport
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.MarkStoppedReportBatchSent(ctx, gen.MarkStoppedReportBatchSentParams{
		ProjectID: string(projectID), ClaimToken: token,
		StoppedPrefix: domain.ReportBatchStoppedPrefix, SentMark: domain.ReportBatchSentMark,
	}); err != nil {
		return errors.Errorf("mark report batch sent: %w", err)
	}
	return nil
}

// MakeStoppedReportsDue lets the reports for target that a person's Stop put
// back be delivered from at on, to follow the message turnID. One that was dropped
// or refused by now cannot be followed. It returns how many reports there are.
func (s *Store) MakeStoppedReportsDue(ctx context.Context, target domain.SessionID, turnID string, at time.Time) (int, error) {
	if target == "" || at.IsZero() {
		return 0, domain.ErrInvalidReport
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if dropped, err := s.queuedTurnDropped(ctx, s.qw, turnID); err != nil || dropped {
		return 0, err
	}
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
