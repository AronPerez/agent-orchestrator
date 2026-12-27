package store

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// OnQueuedNotesDropped registers who is told that a queued message was deleted
// or stopped, and which message took over its hidden block, "" when none did. It
// runs inside that write, before the commit, so it must only take note.
func (s *Store) OnQueuedNotesDropped(listener func(turnID, movedTo string)) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	s.onNotesDropped = listener
}

// followQueuedNotes keeps the notes a dropped queued message carried given when
// its hidden block moved to movedTo, and owed again when it moved nowhere. They
// go out with the next message the person sends. q must be a transaction.
func (s *Store) followQueuedNotes(ctx context.Context, q *gen.Queries, turnID, movedTo string) error {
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
	if s.onNotesDropped != nil {
		s.onNotesDropped(turnID, movedTo)
	}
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
