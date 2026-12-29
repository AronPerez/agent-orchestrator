package store

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// OnQueuedNotesDropped registers who is told that a queued message was dropped
// before its agent got it, and which message took over its hidden block, "" when
// none did. It runs once that is committed, before the next write, so it must not write.
func (s *Store) OnQueuedNotesDropped(listener func(turnID, movedTo string)) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.onNotesDropped = listener
}

// droppedNote is a queued message that was dropped, and which one took its hidden block.
type droppedNote struct{ turnID, movedTo string }

// droppedNotes are the queued messages one write dropped, in order.
type droppedNotes []droppedNote

// inQueueDropTx is inTx for a write that drops queued messages. The caller must hold writeMu.
func (s *Store) inQueueDropTx(ctx context.Context, what string, fn func(*gen.Queries, *droppedNotes) error) error {
	return s.inTx(ctx, what, func(q *gen.Queries) error { return s.droppingNotes(q, fn) })
}

// droppingNotes runs fn, which drops queued messages, in the transaction q. Only
// when that has committed is the listener told: a rolled back drop leaves the notes
// where they were, and whoever looks up the message then finds it dropped.
func (s *Store) droppingNotes(q *gen.Queries, fn func(*gen.Queries, *droppedNotes) error) error {
	var dropped droppedNotes
	if err := fn(q, &dropped); err != nil {
		return err
	}
	if len(dropped) > 0 {
		if s.notesDropping == nil {
			s.notesDropping = map[*gen.Queries]droppedNotes{}
		}
		s.notesDropping[q] = append(s.notesDropping[q], dropped...)
	}
	return nil
}

// endNotesDropping closes the transaction q. Only what it committed is told.
func (s *Store) endNotesDropping(q *gen.Queries, committed bool) {
	dropped := s.notesDropping[q]
	delete(s.notesDropping, q)
	if !committed || s.onNotesDropped == nil {
		return
	}
	for _, notes := range dropped {
		s.onNotesDropped(notes.turnID, notes.movedTo)
	}
}

// ReturnNotesOfTurns has the notes of queued messages whose send never arrived owed again.
func (s *Store) ReturnNotesOfTurns(ctx context.Context, turnIDs []string) error {
	for _, turnID := range turnIDs {
		s.neverArrived.Store(turnID, true)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.inTx(ctx, "return notes", func(q *gen.Queries) error { return s.returnNotes(ctx, q, turnIDs...) })
}

// FailUnsentTurn fails a queued message before anything is sent, and has its notes
// owed again in the same write. They stay given when it no longer waits or a send
// was tried: the agent may have it.
func (s *Store) FailUnsentTurn(ctx context.Context, turnID, errMessage string, now time.Time) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	returned := false
	err := s.inTx(ctx, "fail unsent turn "+turnID, func(q *gen.Queries) error {
		before, err := settleTurn(ctx, q, turnID, nil, domain.TurnStateFailed, errMessage, now)
		if err != nil || !stillUnsent(before) {
			return err
		}
		returned = true
		s.neverArrived.Store(turnID, true)
		return s.returnNotes(ctx, q, turnID)
	})
	if err != nil && returned {
		s.neverArrived.Delete(turnID)
	}
	return err
}

// stillUnsent is ListNeverDeliveredTurns for one turn: dispatch records the
// attempt before it sends anything.
func stillUnsent(turn gen.ConversationTurn) bool {
	return turn.State == domain.TurnStateQueued && !turn.PromotionStartedAt.Valid &&
		turn.ProviderDeliveryState == string(domain.ProviderDeliveryNone) &&
		turn.ProviderTurnID == "" && !turn.StartedAt.Valid && !turn.RolledBackAt.Valid
}

// returnNotes has the notes of queued messages that were dropped owed again. q must be a transaction.
func (s *Store) returnNotes(ctx context.Context, q *gen.Queries, turnIDs ...string) error {
	return s.droppingNotes(q, func(q *gen.Queries, dropped *droppedNotes) error {
		for _, turnID := range turnIDs {
			if err := followQueuedNotes(ctx, q, dropped, turnID, ""); err != nil {
				return err
			}
		}
		return nil
	})
}

// followQueuedNotes keeps the notes a dropped queued message carried given when
// its hidden block moved to movedTo, and owed again when it moved nowhere. They
// go out with the next message the person sends. q must be a transaction.
func followQueuedNotes(ctx context.Context, q *gen.Queries, dropped *droppedNotes, turnID, movedTo string) error {
	if movedTo != "" {
		if err := q.MoveBotRepliesToTurn(ctx, gen.MoveBotRepliesToTurnParams{ToTurnID: movedTo, FromTurnID: turnID}); err != nil {
			return errors.Errorf("move bot replies of turn %s: %w", turnID, err)
		}
	} else {
		if err := q.OweBotRepliesOfTurn(ctx, turnID); err != nil {
			return errors.Errorf("owe bot replies of turn %s: %w", turnID, err)
		}
		if err := q.UnlinkBotRepliesOfTurn(ctx, turnID); err != nil {
			return errors.Errorf("unlink bot replies of turn %s: %w", turnID, err)
		}
	}
	*dropped = append(*dropped, droppedNote{turnID, movedTo})
	return nil
}

// QueuedTurnDropped reports whether a message was deleted, stopped, closed with its
// chat or refused before its agent got any of it.
func (s *Store) QueuedTurnDropped(ctx context.Context, turnID string) (bool, error) {
	return s.queuedTurnDropped(ctx, s.qr, turnID)
}

func (s *Store) queuedTurnDropped(ctx context.Context, q *gen.Queries, turnID string) (bool, error) {
	if _, refused := s.neverArrived.Load(turnID); refused {
		return true, nil
	}
	dropped, err := q.QueuedTurnDropped(ctx, gen.QueuedTurnDroppedParams{ID: turnID, NeverDelivered: domain.TurnErrorNeverDelivered})
	if err != nil {
		return false, errors.Errorf("read whether turn %s was dropped: %w", turnID, err)
	}
	return dropped, nil
}
