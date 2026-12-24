package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// settleMarkingUndelivered runs settle, then marks the turns it closed that the
// agent never received and puts the worker reports they carried back to pending.
// q must be a transaction. Turns settle left waiting are not touched.
func settleMarkingUndelivered(ctx context.Context, q *gen.Queries, session domain.SessionID, settle func() error) error {
	waiting, err := q.ListNeverDeliveredTurns(ctx, session)
	if err != nil {
		return errors.Errorf("list waiting turns of %s: %w", session, err)
	}
	if err := settle(); err != nil {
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
	}
	return nil
}

// ListUndeliveredMessagesOfReceiver returns the messages from other sessions
// closed since then before receiver got them, whose senders are not yet told.
func (s *Store) ListUndeliveredMessagesOfReceiver(ctx context.Context, receiver domain.SessionID, since time.Time) ([]domain.UndeliveredMessage, error) {
	rows, err := s.conversationReader(ctx).ListUndeliveredMessagesOfReceiver(ctx, gen.ListUndeliveredMessagesOfReceiverParams{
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
// receivers got them that sender's chat holds no note about.
func (s *Store) ListUndeliveredMessagesOfSender(ctx context.Context, sender domain.SessionID) ([]domain.UndeliveredMessage, error) {
	rows, err := s.conversationReader(ctx).ListUndeliveredMessagesOfSender(ctx, gen.ListUndeliveredMessagesOfSenderParams{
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
	}
}
