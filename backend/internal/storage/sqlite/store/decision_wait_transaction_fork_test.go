package store

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

func TestDecisionWaitRevisionFollowsOuterCommit(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE decision_sync_conflicts(origin TEXT,origin_seq INTEGER,local_entry_id TEXT,remote_entry_id TEXT,peer_host_id TEXT,detected_at TIMESTAMP,PRIMARY KEY(origin,origin_seq))`); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db, db)
	s.SetDecisionWaitAvailable(true)
	ctx := context.Background()
	conflict := domain.DecisionSyncConflict{Origin: "h_x", OriginSeq: 2, LocalEntryID: "dent_a", RemoteEntryID: "dent_b", PeerHostID: "h_peer", DetectedAt: time.Unix(1700000000, 0).UTC()}
	failure := errors.New("synthetic outer rollback")
	mutate := func(clearConflicts, rollback bool) error {
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
		return s.inTxDB(ctx, "outer proof", func(q *gen.Queries, db gen.DBTX) error {
			err := s.inTx(projectionContext(ctx, q, db), "nested proof", func(nested *gen.Queries) error {
				view := &sqlDecisionApplyView{waitStore: s, ctx: ctx, q: nested}
				if clearConflicts {
					return view.ClearConflicts("h_x")
				}
				_, err := view.RecordConflict(conflict)
				return err
			})
			if err != nil {
				return err
			}
			if rollback {
				return failure
			}
			return nil
		})
	}
	version, _ := s.DecisionWaitVersion(ctx)
	for _, step := range []struct{ clear, rollback, changed bool }{{false, true, false}, {false, false, true}, {false, false, false}, {true, true, false}, {true, false, true}, {true, false, false}} {
		err := mutate(step.clear, step.rollback)
		if (err != nil) != step.rollback {
			t.Fatalf("mutation err=%v, rollback=%v", err, step.rollback)
		}
		next, _ := s.DecisionWaitVersion(ctx)
		want := version.State.Revision
		if step.changed {
			want++
		}
		if next.State.Revision != want {
			t.Fatalf("revision=%d want=%d after %+v", next.State.Revision, want, step)
		}
		select {
		case <-version.Invalidated:
			if !step.changed {
				t.Fatal("rollback/no-op woke wait")
			}
		default:
			if step.changed {
				t.Fatal("committed mutation did not wake wait")
			}
		}
		version = next
	}
	s.writeMu.Lock()
	s.decisionWait.revision = math.MaxInt64
	oldEpoch := s.decisionWait.epoch
	s.invalidateDecisionWait()
	s.writeMu.Unlock()
	version, _ = s.DecisionWaitVersion(ctx)
	if version.State.Epoch == oldEpoch || version.State.Revision != 0 {
		t.Fatal("overflow reused wait identity")
	}
}
