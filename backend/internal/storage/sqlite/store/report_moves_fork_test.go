package store

import (
	"context"
	"errors"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

func TestAFailedCommitAnnouncesNoMove(t *testing.T) {
	s, fault := newWaitCommitStore(t)
	announced := 0
	s.OnReportsMoved(func() { announced++ })
	move := func() error {
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
		return s.inTx(context.Background(), "move", func(q *gen.Queries) error {
			s.moves.add(q, "r")
			if announced > 0 {
				t.Error("announced before the commit")
			}
			return nil
		})
	}
	fault.mode.Store(2)
	if err := move(); !errors.Is(err, errWaitCommitOutcome) {
		t.Fatalf("move = %v", err)
	}
	if announced != 0 || len(s.moves.unrouted()) != 0 || len(s.moves.open) != 0 {
		t.Fatalf("after the failed commit: announced %d, %+v", announced, s.moves)
	}
	fault.mode.Store(0)
	if err := move(); err != nil {
		t.Fatal(err)
	}
	if announced != 1 || len(s.moves.unrouted()) != 1 {
		t.Fatalf("after the commit: announced %d, %+v", announced, s.moves)
	}
}
