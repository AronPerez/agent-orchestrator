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
