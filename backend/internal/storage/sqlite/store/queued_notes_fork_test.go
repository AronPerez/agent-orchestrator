package store

import (
	"context"
	"errors"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// A drop that is rolled back leaves the message queued with its notes, so nobody
// may be told that they are gone.
func TestARolledBackDropTellsNobodyAboutItsNotes(t *testing.T) {
	s, fault := newWaitCommitStore(t)
	var told []string
	s.OnQueuedNotesDropped(func(turnID, movedTo string) { told = append(told, turnID+">"+movedTo) })
	refused := errors.New("a later write failed")
	drop := func(after error) error {
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
		return s.inQueueDropTx(context.Background(), "drop", func(_ *gen.Queries, dropped *droppedNotes) error {
			*dropped = append(*dropped, droppedNote{"first", "second"}, droppedNote{"second", ""})
			return after
		})
	}

	if err := drop(refused); !errors.Is(err, refused) || len(told) != 0 {
		t.Fatalf("after a failed write: err %v, told %q, want nothing told", err, told)
	}
	fault.mode.Store(2) // the commit rolls back
	if err := drop(nil); !errors.Is(err, errWaitCommitOutcome) || len(told) != 0 {
		t.Fatalf("after a failed commit: err %v, told %q, want nothing told", err, told)
	}
	fault.mode.Store(0)
	if err := drop(nil); err != nil || len(told) != 2 || told[0] != "first>second" || told[1] != "second>" {
		t.Fatalf("after the commit: err %v, told %q, want both in order", err, told)
	}
}

// Closing a chat can be one step of a bigger write. Its notes are told only once
// that whole write is saved.
func TestADropInsideABiggerWriteIsToldWhenThatIsSaved(t *testing.T) {
	s, _ := newWaitCommitStore(t)
	var told []string
	s.OnQueuedNotesDropped(func(turnID, _ string) { told = append(told, turnID) })
	refused := errors.New("a later write failed")
	ctx := context.Background()
	closeInside := func(after error) error {
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
		return s.inTxDB(ctx, "replace the chat", func(q *gen.Queries, db gen.DBTX) error {
			if err := s.inQueueDropTx(projectionContext(ctx, q, db), "close", func(_ *gen.Queries, dropped *droppedNotes) error {
				*dropped = append(*dropped, droppedNote{turnID: "closed"})
				return nil
			}); err != nil {
				return err
			}
			if len(told) != 0 {
				t.Errorf("told %q before the bigger write was saved", told)
			}
			return after
		})
	}

	if err := closeInside(refused); !errors.Is(err, refused) || len(told) != 0 {
		t.Fatalf("after a failed write: err %v, told %q, want nothing told", err, told)
	}
	if err := closeInside(nil); err != nil || len(told) != 1 || told[0] != "closed" {
		t.Fatalf("after the commit: err %v, told %q, want it told once", err, told)
	}
}
