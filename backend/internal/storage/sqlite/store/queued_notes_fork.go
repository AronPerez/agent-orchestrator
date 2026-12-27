package store

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// OnQueuedNotesDropped registers who is told that a queued message was deleted
// or stopped, and which message took over its hidden block, "" when none did. It
// runs once that is committed, before the next write, so it must not write.
func (s *Store) OnQueuedNotesDropped(listener func(turnID, movedTo string)) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.onNotesDropped = listener
}

// droppedNote is a queued message that was dropped, and which one took its hidden block.
type droppedNote struct{ turnID, movedTo string }

// droppedNotes are the queued messages one write dropped, in order.
type droppedNotes []droppedNote

// inQueueDropTx is inTx for a write that drops queued messages. Only when it has
// committed is the listener told: a rolled back drop leaves the notes where they
// were, and whoever looks up the message then finds it dropped. The caller must
// hold writeMu.
func (s *Store) inQueueDropTx(ctx context.Context, what string, fn func(*gen.Queries, *droppedNotes) error) error {
	var dropped droppedNotes
	if err := s.inTx(ctx, what, func(q *gen.Queries) error { return fn(q, &dropped) }); err != nil {
		return err
	}
	if s.onNotesDropped != nil {
		for _, notes := range dropped {
			s.onNotesDropped(notes.turnID, notes.movedTo)
		}
	}
	return nil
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

// QueuedTurnDropped reports whether a message was deleted or stopped while it
// still waited, so its agent never got it.
func (s *Store) QueuedTurnDropped(ctx context.Context, turnID string) (bool, error) {
	dropped, err := s.qr.QueuedTurnDropped(ctx, turnID)
	if err != nil {
		return false, errors.Errorf("read whether turn %s was dropped: %w", turnID, err)
	}
	return dropped, nil
}
