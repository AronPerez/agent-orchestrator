package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// ChangeSessionManager stores who a worker reports to from now on. In the same
// write its undelivered reports go to the new manager, waiting questions move to
// the stream they now belong to, and the notices of the change are stored. A
// refusal is a *domain.ManagerChangeRefusedError.
func (s *Store) ChangeSessionManager(ctx context.Context, change domain.ManagerChange) (domain.ManagerChanged, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	out := domain.ManagerChanged{Manager: change.Manager}
	err := s.inTx(ctx, "change session manager", func(q *gen.Queries) error {
		worker, err := s.checkManagerChange(ctx, q, change)
		if err != nil {
			return err
		}
		out.Previous = worker.ManagerSessionID
		if out.Previous == change.Manager {
			return nil
		}
		before := worker.Manager()
		worker.ManagerSessionID = change.Manager
		if err := checkManagerLoop(ctx, q, worker); err != nil {
			return err
		}
		if err := q.SetSessionManager(ctx, gen.SetSessionManagerParams{
			ManagerSessionID: string(change.Manager), UpdatedAt: change.At, ID: worker.ID,
		}); err != nil {
			return err
		}
		manager, found, err := sessionInTx(ctx, q, worker.Manager())
		if err != nil {
			return err
		}
		target := domain.ReportTarget(worker, manager, found)
		if target != "" {
			if err := q.LimitOpenWatchesOfSession(ctx, gen.LimitOpenWatchesOfSessionParams{
				DueAt: nullTime(change.At.Add(domain.DefaultWatchTimeout)), SessionID: string(worker.ID),
			}); err != nil {
				return err
			}
		}
		if err := s.redirectReports(ctx, q, worker, target, change.At); err != nil {
			return err
		}
		if worker.Manager() == before {
			return nil
		}
		waiting, err := waitingDecisions(ctx, q, change.LedgerOrigin)
		if err != nil {
			return err
		}
		moved, err := moveDecisions(ctx, q, worker.ProjectID, waiting[worker.ProjectID], change.At)
		if err != nil {
			return err
		}
		out.MovedQuestions = len(moved)
		return storeManagerNotices(ctx, q, change, worker, manager, found)
	})
	if err != nil {
		return domain.ManagerChanged{}, err
	}
	return out, nil
}

func sessionInTx(ctx context.Context, q *gen.Queries, id domain.SessionID) (domain.SessionRecord, bool, error) {
	if id == "" {
		return domain.SessionRecord{}, false, nil
	}
	row, err := q.GetSession(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.SessionRecord{}, false, nil
	}
	if err != nil {
		return domain.SessionRecord{}, false, errors.Errorf("read session %s: %w", id, err)
	}
	return rowToRecord(row), true, nil
}

func (s *Store) checkManagerChange(ctx context.Context, q *gen.Queries, change domain.ManagerChange) (domain.SessionRecord, error) {
	refuse := func(reason domain.ManagerRefusal, id domain.SessionID) error {
		return &domain.ManagerChangeRefusedError{Reason: reason, Session: id}
	}
	worker, found, err := sessionInTx(ctx, q, change.Worker)
	if err != nil {
		return worker, err
	}
	if !found {
		return worker, refuse(domain.ManagerRefusedUnknownSession, change.Worker)
	}
	if reason := domain.ManagedWorkerRefusal(worker); reason != "" {
		return worker, refuse(reason, worker.ID)
	}
	if change.Manager == "" || change.Manager == worker.ManagerSessionID {
		return worker, nil
	}
	return worker, s.checkManager(ctx, q, worker, change.Manager)
}

// checkManager refuses id when it cannot be the manager of worker.
func (s *Store) checkManager(ctx context.Context, q *gen.Queries, worker domain.SessionRecord, id domain.SessionID) error {
	manager, found, err := sessionInTx(ctx, q, id)
	if err != nil {
		return err
	}
	if !found {
		return &domain.ManagerChangeRefusedError{Reason: domain.ManagerRefusedUnknown, Session: id}
	}
	moved := false
	if manager.IsTerminated {
		if _, moved, err = s.SessionMovedTo(ctx, id); err != nil {
			return err
		}
	}
	if reason := domain.ManagerRefusalFor(worker, manager, moved); reason != "" {
		return &domain.ManagerChangeRefusedError{Reason: reason, Session: id}
	}
	return nil
}

// checkNewSessionManager refuses a session about to be stored under a manager
// it cannot have. The caller holds writeMu until the session is stored, so the
// manager cannot close in between. Nobody reports to a new session yet, so it
// cannot make a loop.
func (s *Store) checkNewSessionManager(ctx context.Context, q *gen.Queries, rec domain.SessionRecord) error {
	if rec.ManagerSessionID == "" {
		return nil
	}
	if reason := domain.ManagedWorkerRefusal(rec); reason != "" {
		return &domain.ManagerChangeRefusedError{Reason: reason, Session: rec.ID}
	}
	return s.checkManager(ctx, q, rec, rec.ManagerSessionID)
}

func checkManagerLoop(ctx context.Context, q *gen.Queries, worker domain.SessionRecord) error {
	seen := map[domain.SessionID]bool{}
	for id := worker.Manager(); id != "" && !seen[id]; {
		if id == worker.ID {
			return &domain.ManagerChangeRefusedError{Reason: domain.ManagerRefusedLoop, Session: worker.Manager()}
		}
		seen[id] = true
		next, _, err := sessionInTx(ctx, q, id)
		if err != nil {
			return err
		}
		id = next.Manager()
	}
	return nil
}

func storeManagerNotices(ctx context.Context, q *gen.Queries, change domain.ManagerChange, worker, manager domain.SessionRecord, found bool) error {
	// An unsent notice of an earlier change is no longer true.
	if err := q.DeleteManagerChangeNotices(ctx, string(worker.ID)); err != nil {
		return err
	}
	var to, orchestrator *domain.SessionRecord
	if found && !manager.IsTerminated {
		to = &manager
	} else if worker.ProjectID != "" {
		rows, err := q.ListSessionsByProject(ctx, optionalProjectID(worker.ProjectID))
		if err != nil {
			return err
		}
		sessions := make([]domain.SessionRecord, len(rows))
		for i, row := range rows {
			sessions[i] = rowToRecord(gen.GetSessionRow(row))
		}
		if active, ok := domain.ActiveOrchestrator(sessions); ok {
			orchestrator = &active
		}
	}
	for _, notice := range domain.ManagerChangeNotices(change, worker, to, orchestrator) {
		if err := q.CreateManagerChangeNotice(ctx, gen.CreateManagerChangeNoticeParams{
			ID: notice.ID, WorkerSessionID: string(notice.Worker), ReceiverSessionID: string(notice.Receiver),
			Message: notice.Message, CreatedAt: notice.CreatedAt,
		}); err != nil {
			return err
		}
	}
	return nil
}

// redirectReports sends worker's undelivered reports to target. One in delivery
// goes there only if that delivery fails.
func (s *Store) redirectReports(ctx context.Context, q *gen.Queries, worker domain.SessionRecord, target domain.SessionID, now time.Time) error {
	if worker.ProjectID == "" && target == "" {
		return nil // Nobody gets reports there, so they wait where they are.
	}
	rows, err := q.ListReportsToMove(ctx, string(worker.ID))
	if err != nil {
		return errors.Errorf("list reports of %s: %w", worker.ID, err)
	}
	for _, row := range rows {
		to := sql.NullString{String: string(target), Valid: row.TargetSessionID != string(target)}
		if to == row.MovesToSessionID {
			continue
		}
		if err := q.SetReportMove(ctx, gen.SetReportMoveParams{MovesToSessionID: to, ID: row.ID}); err != nil {
			return errors.Errorf("move report %s: %w", row.ID, err)
		}
	}
	return s.moveReadyReports(ctx, q, now)
}

// moveReadyReports moves the reports that are to go to another manager and that
// nobody is delivering now. q must be a transaction.
func (s *Store) moveReadyReports(ctx context.Context, q *gen.Queries, now time.Time) error {
	rows, err := q.ListReportsReadyToMove(ctx)
	if err != nil {
		return errors.Errorf("list reports to move: %w", err)
	}
	for _, row := range rows {
		due := domain.ReportDueAt(domain.ReportState(row.State), row.CreatedAt)
		if reportFromGen(row).IsStallAlert() {
			due = row.CreatedAt
		}
		if _, err := q.MoveReport(ctx, gen.MoveReportParams{
			TargetSessionID: row.MovesToSessionID.String, MovedAt: nullTime(now), AvailableAt: due, ID: row.ID,
		}); err != nil {
			return errors.Errorf("move report %s: %w", row.ID, err)
		}
		s.moves.add(q, row.ID)
	}
	return nil
}

// putBackReports runs put, which returns claimed reports to waiting, and moves
// those that are to go to another manager in the same write.
func (s *Store) putBackReports(ctx context.Context, what string, put func(*gen.Queries) (int, error)) (int, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n := 0
	err := s.inTx(ctx, what, func(q *gen.Queries) error {
		var err error
		if n, err = put(q); err != nil {
			return err
		}
		return s.moveReadyReports(ctx, q, time.Now().UTC())
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// failedReports counts the reports that failed for good; the others move on.
func failedReports(rows []gen.Report) int {
	n := 0
	for _, row := range rows {
		if row.DeliveryState == string(domain.ReportFailed) {
			n++
		}
	}
	return n
}

// KeepReportBatchWithRecipient records that the claimed batch may have reached
// its recipient, so that no manager change sends it to a second one.
func (s *Store) KeepReportBatchWithRecipient(ctx context.Context, projectID domain.ProjectID, token string) error {
	if token == "" {
		return domain.ErrInvalidReport
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.KeepReportBatchWithRecipient(ctx, gen.KeepReportBatchWithRecipientParams{ProjectID: string(projectID), ClaimToken: token}); err != nil {
		return errors.Errorf("keep report batch with its recipient: %w", err)
	}
	return nil
}

// ReturnReportBatchToRecipient puts the claimed batch back to waiting until at
// and records, in the same write, what KeepReportBatchWithRecipient does.
func (s *Store) ReturnReportBatchToRecipient(ctx context.Context, projectID domain.ProjectID, token string, at time.Time, lastError string) error {
	if token == "" || at.IsZero() {
		return domain.ErrInvalidReport
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.inTx(ctx, "return report batch to its recipient", func(q *gen.Queries) error {
		if err := q.KeepReportBatchWithRecipient(ctx, gen.KeepReportBatchWithRecipientParams{ProjectID: string(projectID), ClaimToken: token}); err != nil {
			return err
		}
		_, err := q.DeferReportBatch(ctx, gen.DeferReportBatchParams{
			ProjectID: string(projectID), ClaimToken: token, AvailableAt: at, LastError: lastError,
		})
		return err
	})
}

// retargetNewReport sends a report just stored to its worker's present manager
// when that changed after the report's target was worked out.
func retargetNewReport(ctx context.Context, q *gen.Queries, rec domain.ReportRecord, row gen.Report) (gen.Report, error) {
	if rec.FiledUnder == nil || rec.FollowUpID != "" {
		return row, nil
	}
	worker, found, err := sessionInTx(ctx, q, rec.SessionID)
	if err != nil || !found || worker.ManagerSessionID == *rec.FiledUnder {
		return row, err
	}
	manager, found, err := sessionInTx(ctx, q, worker.Manager())
	if err != nil {
		return row, err
	}
	return q.RetargetReport(ctx, gen.RetargetReportParams{TargetSessionID: string(domain.ReportTarget(worker, manager, found)), ID: row.ID})
}

// newReportBatchID names a new batch after its first report. The recipient of a
// report that came back to it may still have a message with the report's old name.
func newReportBatchID(ctx context.Context, q *gen.Queries, firstID string) (string, error) {
	first, err := q.GetReport(ctx, firstID)
	if err != nil {
		return "", err
	}
	if first.MovedAt.Valid {
		return fmt.Sprintf("report-batch:%s:moved:%d", firstID, first.MovedAt.Time.UnixNano()), nil
	}
	return "report-batch:" + firstID, nil
}

// ListManagerChangeNotices returns the notices not sent yet, oldest first.
func (s *Store) ListManagerChangeNotices(ctx context.Context) ([]domain.ManagerChangeNotice, error) {
	rows, err := s.qr.ListManagerChangeNotices(ctx)
	if err != nil {
		return nil, errors.Errorf("list manager change notices: %w", err)
	}
	out := make([]domain.ManagerChangeNotice, len(rows))
	for i, row := range rows {
		out[i] = domain.ManagerChangeNotice{
			ID: row.ID, Worker: domain.SessionID(row.WorkerSessionID), Receiver: domain.SessionID(row.ReceiverSessionID),
			Message: row.Message, Sending: row.Sending != 0, CreatedAt: row.CreatedAt,
		}
	}
	return out, nil
}

// SetManagerChangeNoticeSending records whether a notice is being sent. It is
// false when a newer change took the notice back.
func (s *Store) SetManagerChangeNoticeSending(ctx context.Context, id string, sending bool) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := s.qw.SetManagerChangeNoticeSending(ctx, gen.SetManagerChangeNoticeSendingParams{Sending: boolInt(sending), ID: id})
	if err != nil {
		return false, errors.Errorf("mark manager change notice %s: %w", id, err)
	}
	return n > 0, nil
}

// DeleteManagerChangeNotice forgets a notice that was sent or cannot be.
func (s *Store) DeleteManagerChangeNotice(ctx context.Context, id string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.qw.DeleteManagerChangeNotice(ctx, id); err != nil {
		return errors.Errorf("delete manager change notice %s: %w", id, err)
	}
	return nil
}
