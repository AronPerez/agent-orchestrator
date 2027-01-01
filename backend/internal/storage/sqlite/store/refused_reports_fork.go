package store

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// FailRefusedBatch fails a message whose send never arrived and the followers sent
// with it, and puts back what the messages in giveBack carried in the same write:
// their notes are owed again and their worker reports wait for the next message.
// A usage limit holds the queue as in SettleRefusedBatchLead. It returns the
// messages that had reports and gave all of them back.
func (s *Store) FailRefusedBatch(ctx context.Context, turnID, errMessage string, followers []string, followerMessage string, giveBack []string, now time.Time) ([]string, error) {
	for _, id := range giveBack {
		s.neverArrived.Store(id, true)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var gaveBack []string
	err := s.inTx(ctx, "fail refused batch", func(q *gen.Queries) error {
		if err := failQueuedBatch(ctx, q, followers, followerMessage, now, false); err != nil {
			return err
		}
		if _, err := settleTurn(ctx, q, turnID, followers, domain.TurnStateFailed, errMessage, now); err != nil {
			return err
		}
		var carried []string
		for _, id := range giveBack {
			empty, err := gaveReportsBack(ctx, q, id)
			if err != nil {
				return errors.Errorf("read whether turn %s carries reports: %w", id, err)
			}
			if !empty {
				carried = append(carried, id)
			}
		}
		if err := s.returnUnsent(ctx, q, giveBack, now); err != nil {
			return err
		}
		for _, id := range carried {
			gave, err := gaveReportsBack(ctx, q, id)
			if err != nil {
				return errors.Errorf("read whether turn %s gave its reports back: %w", id, err)
			}
			if gave {
				gaveBack = append(gaveBack, id)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return gaveBack, nil
}

// FailUnsentTurn is FailUnsentTurns for one message.
func (s *Store) FailUnsentTurn(ctx context.Context, turnID, errMessage string, now time.Time) error {
	return s.FailUnsentTurns(ctx, []string{turnID}, errMessage, now)
}

// FailUnsentTurns fails queued messages of one chat before anything is sent, and
// puts back what they carried in the same write, as FailRefusedBatch does. It
// stays with one that no longer waits or whose send was tried: the agent may have it.
func (s *Store) FailUnsentTurns(ctx context.Context, turnIDs []string, errMessage string, now time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var unsent []string
	err := s.inTx(ctx, "fail unsent turns", func(q *gen.Queries) error {
		for _, turnID := range turnIDs {
			before, err := settleTurn(ctx, q, turnID, nil, domain.TurnStateFailed, errMessage, now)
			if err != nil {
				return err
			}
			if stillUnsent(before) {
				unsent = append(unsent, turnID)
				s.neverArrived.Store(turnID, true)
			}
		}
		return s.returnUnsent(ctx, q, unsent, now)
	})
	if err != nil {
		for _, turnID := range unsent {
			s.neverArrived.Delete(turnID)
		}
	}
	return err
}

// returnUnsent puts back what failed messages of one chat carried. As after a
// person's Stop, the reports start nothing by themselves, or each refusal would
// bring the next one. They go with the next message, or follow one of the person's
// that waits already. q must be a transaction.
func (s *Store) returnUnsent(ctx context.Context, q *gen.Queries, turnIDs []string, now time.Time) error {
	if len(turnIDs) == 0 {
		return nil
	}
	if err := s.returnNotes(ctx, q, turnIDs...); err != nil {
		return err
	}
	turn, err := q.SelectConversationTurnByID(ctx, turnIDs[0])
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return errors.Errorf("read unsent turn %s: %w", turnIDs[0], err)
	}
	session := turn.HandledBySessionID
	if session == "" || turn.HandledByReviewID.Valid {
		return nil // Only a session is sent reports, not the reviewer of its work.
	}
	waiting, err := q.SelectQueuedConversationBatch(ctx, turn.ConversationID)
	if err != nil {
		return errors.Errorf("read what waits behind turn %s: %w", turn.ID, err)
	}
	followed := personsNextQueued(waiting, nil) != ""
	if !followed {
		if err := holdDueStoppedReports(ctx, q, session); err != nil {
			return err
		}
	}
	returned, err := requeueUnsentReports(ctx, q, turnIDs)
	if err != nil {
		return err
	}
	if err := s.moveReadyReports(ctx, q, now); err != nil {
		return err
	}
	if len(returned) == 0 {
		return nil
	}
	at := domain.ReportHeldUntil
	if followed {
		at = now
	}
	if err := holdStoppedReports(ctx, q, session, turn.ID, returned, at); err != nil {
		return err
	}
	if followed && s.onUndelivered != nil {
		s.onUndelivered(session, now)
	}
	return nil
}

// requeueUnsentReports is requeueReportsOfTurn for messages the agent never got.
func requeueUnsentReports(ctx context.Context, q *gen.Queries, turnIDs []string) ([]gen.Report, error) {
	var returned []gen.Report
	for _, turnID := range turnIDs {
		reports, err := requeueReportsOfTurn(ctx, q, turnID, true)
		if err != nil {
			return nil, err
		}
		returned = append(returned, reports...)
	}
	return returned, nil
}

// settleReturningUntried runs settle, which ends session's work after its agent
// connection was lost, and puts back the reports of messages that were taken from
// the queue without the agent being asked. Nobody refused those, so they are due
// again. One that settle leaves alone may be on its way in another chat of session,
// so it keeps its reports. What the chat shows stays, and NeverSentMessages lists
// each closed one from now on. q must be a transaction.
func settleReturningUntried(ctx context.Context, q *gen.Queries, session domain.SessionID, settle func() error) (returned bool, err error) {
	untried, err := q.ListUntriedTurns(ctx, session)
	if err != nil {
		return false, errors.Errorf("list untried turns of %s: %w", session, err)
	}
	if err := settle(); err != nil {
		return false, err
	}
	left, err := q.ListUntriedTurns(ctx, session)
	if err != nil {
		return false, errors.Errorf("list untried turns left of %s: %w", session, err)
	}
	closed := slices.DeleteFunc(untried, func(turnID string) bool { return slices.Contains(left, turnID) })
	if err := q.ClearSendOfUntriedTurns(ctx, closed); err != nil {
		return false, errors.Errorf("clear the send of untried turns of %s: %w", session, err)
	}
	reports, err := requeueUnsentReports(ctx, q, closed)
	return len(reports) > 0, err
}

// settleUnbound runs settle for a turn that was in flight when the connection to
// session's agent was lost, while the agent itself kept running.
func (s *Store) settleUnbound(ctx context.Context, session domain.SessionID, now time.Time, settle func(*gen.Queries) error) error {
	if q, ok := ctx.Value(conversationProjectionTxKey{}).(*gen.Queries); !ok || q == nil {
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
	}
	return s.inTx(ctx, "settle unbound turn", func(q *gen.Queries) error {
		returned, err := settleReturningUntried(ctx, q, session, func() error { return settle(q) })
		if err != nil {
			return err
		}
		if returned && s.onUndelivered != nil {
			s.onUndelivered(session, now)
		}
		return s.moveReadyReports(ctx, q, now)
	})
}

// deliveryStateVersion is the migration that added provider_delivery_state.
const deliveryStateVersion = 20261118195032454

// NeverSentMessages lists the messages of those turns that failed and provably never
// went to the agent. A message from before the database recorded attempts can look the
// same although it was sent, so only one requested after that is proven.
func (s *Store) NeverSentMessages(ctx context.Context, turnIDs []string) ([]domain.ConversationMessage, error) {
	rows, err := s.qr.ListNeverSentMessages(ctx, turnIDs)
	if err != nil {
		return nil, errors.Errorf("list messages that were never sent: %w", err)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	var recording sql.NullTime
	err = s.readDB.QueryRowContext(ctx, `SELECT tstamp FROM goose_db_version
WHERE version_id = ? AND is_applied = 1 ORDER BY tstamp DESC LIMIT 1`, deliveryStateVersion).Scan(&recording)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, errors.Errorf("read since when sends are recorded: %w", err)
	}
	var messages []domain.ConversationMessage
	for _, row := range rows {
		// The migration's time is cut to whole seconds.
		if recording.Valid && row.RequestedAt.After(recording.Time.Add(time.Second)) {
			messages = append(messages, domain.ConversationMessage{
				TurnID: row.TurnID, Text: row.Text,
				Origin: row.Origin, SenderSessionID: row.SenderSessionID, AuthoredByUser: row.AuthoredByUser != 0,
			})
		}
	}
	return messages, nil
}

// TurnsThatGaveReportsBack lists those of the messages that failed or were stopped
// before the agent got them and that none of the worker reports in their text belong
// to any more, except ReportsLeftWithTurn.
func (s *Store) TurnsThatGaveReportsBack(ctx context.Context, turnIDs []string) ([]string, error) {
	gave, err := s.qr.ListTurnsThatGaveReportsBack(ctx, turnIDs)
	if err != nil {
		return nil, errors.Errorf("read which of %d turns gave their reports back: %w", len(turnIDs), err)
	}
	return gave, nil
}

// TurnGaveReportsBack is TurnsThatGaveReportsBack for one message.
func (s *Store) TurnGaveReportsBack(ctx context.Context, turnID string) (bool, error) {
	gave, err := s.TurnsThatGaveReportsBack(ctx, []string{turnID})
	return len(gave) > 0, err
}

func gaveReportsBack(ctx context.Context, q *gen.Queries, turnID string) (bool, error) {
	gave, err := q.ListTurnsThatGaveReportsBack(ctx, []string{turnID})
	return len(gave) > 0, err
}

// ReportsLeftWithTurn lists what a message that gave its reports back kept: the
// results of subagents that the stop ended.
func (s *Store) ReportsLeftWithTurn(ctx context.Context, turnID string) ([]domain.ReportRecord, error) {
	rows, err := s.qr.ListReportsLeftWithTurn(ctx, turnID)
	if err != nil {
		return nil, errors.Errorf("list reports left with turn %s: %w", turnID, err)
	}
	return s.reportsWithOutputs(ctx, orderedReportRows(rows))
}
