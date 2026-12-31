package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// OnMessagesUndelivered registers who is told that closing a session's work,
// stamped since, left messages undelivered. It runs inside the close, before the
// commit, so it must only hand off.
func (s *Store) OnMessagesUndelivered(listener func(receiver domain.SessionID, since time.Time)) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.onUndelivered = listener
}

// settleMarkingUndelivered runs settle, then marks the turns it closed that the
// agent never received. The worker reports they carried go back to pending, and
// their notes are owed again. q must be a transaction. Turns settle left waiting
// are not touched.
func (s *Store) settleMarkingUndelivered(ctx context.Context, q *gen.Queries, session domain.SessionID, now time.Time, settle func() error) error {
	waiting, err := q.ListNeverDeliveredTurns(ctx, session)
	if err != nil {
		return errors.Errorf("list waiting turns of %s: %w", session, err)
	}
	undelivered, err := settleReturningUntried(ctx, q, session, settle)
	if err != nil {
		return err
	}
	for _, turnID := range waiting {
		closed, err := q.MarkClosedTurnNeverDelivered(ctx, gen.MarkClosedTurnNeverDeliveredParams{
			ErrorMessage: domain.TurnErrorNeverDelivered, ID: turnID,
		})
		if err != nil {
			return errors.Errorf("mark turn %s never delivered: %w", turnID, err)
		}
		if closed == 0 {
			continue
		}
		if err := q.RequeueReportsOfUndeliveredTurn(ctx, turnID); err != nil {
			return errors.Errorf("requeue reports of turn %s: %w", turnID, err)
		}
		if err := s.returnNotes(ctx, q, turnID); err != nil {
			return err
		}
		undelivered = true
	}
	if undelivered && s.onUndelivered != nil {
		s.onUndelivered(session, now)
	}
	return s.moveReadyReports(ctx, q, now)
}

// afterCurrentWrite reads once the close that set off a note has committed.
func (s *Store) afterCurrentWrite(ctx context.Context) *gen.Queries {
	_, unlock := s.conversationWriter(ctx)
	unlock()
	return s.conversationReader(ctx)
}

// ListUndeliveredMessagesOfReceiver returns the messages from other sessions
// closed since then before receiver got them, whose senders are not yet told.
func (s *Store) ListUndeliveredMessagesOfReceiver(ctx context.Context, receiver domain.SessionID, since time.Time) ([]domain.UndeliveredMessage, error) {
	rows, err := s.afterCurrentWrite(ctx).ListUndeliveredMessagesOfReceiver(ctx, gen.ListUndeliveredMessagesOfReceiverParams{
		SessionID: receiver, Since: sql.NullTime{Time: since, Valid: true},
		ErrorMessage: domain.TurnErrorNeverDelivered, NoticePrefix: domain.UndeliveredNoticePrefix,
	})
	if err != nil {
		return nil, errors.Errorf("list undelivered messages to %s: %w", receiver, err)
	}
	messages := make([]domain.UndeliveredMessage, len(rows))
	for i, row := range rows {
		messages[i] = undeliveredMessage(row)
	}
	return messages, nil
}

// ListUndeliveredMessagesOfSender returns sender's messages closed before their
// receivers got them that sender is not yet told about.
func (s *Store) ListUndeliveredMessagesOfSender(ctx context.Context, sender domain.SessionID) ([]domain.UndeliveredMessage, error) {
	rows, err := s.afterCurrentWrite(ctx).ListUndeliveredMessagesOfSender(ctx, gen.ListUndeliveredMessagesOfSenderParams{
		SessionID: string(sender), ErrorMessage: domain.TurnErrorNeverDelivered, NoticePrefix: domain.UndeliveredNoticePrefix,
	})
	if err != nil {
		return nil, errors.Errorf("list undelivered messages from %s: %w", sender, err)
	}
	messages := make([]domain.UndeliveredMessage, len(rows))
	for i, row := range rows {
		messages[i] = undeliveredMessage(gen.ListUndeliveredMessagesOfReceiverRow(row))
	}
	return messages, nil
}

func undeliveredMessage(row gen.ListUndeliveredMessagesOfReceiverRow) domain.UndeliveredMessage {
	return domain.UndeliveredMessage{
		TurnID: row.TurnID, Receiver: row.ReceiverSessionID, Sender: domain.SessionID(row.SenderSessionID), Text: row.Text,
		LostNotes: int(row.LostNotes),
	}
}
