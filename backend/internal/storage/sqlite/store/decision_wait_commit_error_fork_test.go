package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	modernsqlite "modernc.org/sqlite"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

var waitCommitDriverSequence atomic.Uint64
var errWaitCommitOutcome = errors.New("synthetic commit outcome unknown")

type waitCommitDriver struct {
	driver.Driver
	mode atomic.Int32
}

func (d *waitCommitDriver) Open(name string) (driver.Conn, error) {
	conn, err := d.Driver.Open(name)
	if err != nil {
		return nil, err
	}
	return waitCommitConnection{Conn: conn, state: d}, nil
}

type waitCommitConnection struct {
	driver.Conn
	state *waitCommitDriver
}

func (c waitCommitConnection) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c waitCommitConnection) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	conn, ok := c.Conn.(driver.ConnBeginTx)
	if !ok {
		return nil, errors.New("synthetic driver lacks context transactions")
	}
	tx, err := conn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return waitCommitTransaction{Tx: tx, state: c.state}, nil
}

type waitCommitTransaction struct {
	driver.Tx
	state *waitCommitDriver
}

func (tx waitCommitTransaction) Commit() error {
	mode := tx.state.mode.Load()
	if mode == 2 {
		if err := tx.Rollback(); err != nil {
			return err
		}
		return errWaitCommitOutcome
	}
	if err := tx.Tx.Commit(); err != nil {
		return err
	}
	if mode == 1 {
		return errWaitCommitOutcome
	}
	return nil
}

func newWaitCommitStore(t *testing.T) (*Store, *waitCommitDriver) {
	t.Helper()
	fault := &waitCommitDriver{Driver: &modernsqlite.Driver{}}
	name := fmt.Sprintf("wait-commit-proof-%d", waitCommitDriverSequence.Add(1))
	sql.Register(name, fault)
	db, err := sql.Open(name, filepath.Join(t.TempDir(), "wait.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	for _, statement := range []string{
		`CREATE TABLE decision_sync_conflicts(origin TEXT,origin_seq INTEGER,local_entry_id TEXT,remote_entry_id TEXT,peer_host_id TEXT,detected_at TIMESTAMP,PRIMARY KEY(origin,origin_seq))`,
		`CREATE TABLE status_proof(value INTEGER)`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	s := NewStore(db, db)
	s.SetDecisionWaitAvailable(true)
	return s, fault
}

func waitCommitConflict() domain.DecisionSyncConflict {
	return domain.DecisionSyncConflict{Origin: "h_synthetic", OriginSeq: 2, LocalEntryID: "dent_local", RemoteEntryID: "dent_remote", PeerHostID: "h_peer", DetectedAt: time.Unix(1700000000, 0).UTC()}
}

func TestDecisionWaitUncertainCommitRejectsPriorVersion(t *testing.T) {
	for _, mode := range []int32{1, 2} {
		t.Run(map[int32]string{1: "applied_then_error", 2: "rolled_back_then_error"}[mode], func(t *testing.T) {
			s, fault := newWaitCommitStore(t)
			ctx := context.Background()
			before, _ := s.DecisionWaitVersion(ctx)
			fault.mode.Store(mode)
			s.writeMu.Lock()
			err := s.inTxDB(ctx, "uncertain outer commit", func(q *gen.Queries, db gen.DBTX) error {
				return s.inTx(projectionContext(ctx, q, db), "nested conflict", func(nested *gen.Queries) error {
					_, err := (&sqlDecisionApplyView{waitStore: s, ctx: ctx, q: nested}).RecordConflict(waitCommitConflict())
					return err
				})
			})
			s.writeMu.Unlock()
			if !errors.Is(err, errWaitCommitOutcome) {
				t.Fatalf("outer commit error = %v", err)
			}
			var rows int
			if err := s.readDB.QueryRow(`SELECT COUNT(*) FROM decision_sync_conflicts`).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			after, _ := s.DecisionWaitVersion(ctx)
			t.Logf("commit mode=%d actual conflict rows=%d prior wait epoch retained=%v", mode, rows, before.State.Epoch == after.State.Epoch)
			if rows != map[int32]int{1: 1, 2: 0}[mode] {
				t.Fatal("fault driver did not produce its intended database outcome")
			}
			if after.State.Epoch == before.State.Epoch {
				t.Fatal("uncertain mutating commit retained a reusable prior wait epoch")
			}
			select {
			case <-before.Invalidated:
			default:
				t.Fatal("uncertain history did not wake held waits")
			}
			if len(s.decisionWait.transactions) != 0 {
				t.Fatal("uncertain commit leaked transaction metadata")
			}
		})
	}
}

func TestDecisionWaitNonDecisionTransactionsAndRollbackUnchanged(t *testing.T) {
	for _, scenario := range []string{"status_commit", "status_uncertain_commit", "status_rollback", "conflict_rollback", "conflict_noop_uncertain_commit"} {
		t.Run(scenario, func(t *testing.T) {
			s, fault := newWaitCommitStore(t)
			ctx := context.Background()
			if scenario == "conflict_noop_uncertain_commit" {
				s.writeMu.Lock()
				err := s.inTx(ctx, "seed conflict", func(q *gen.Queries) error {
					_, err := (&sqlDecisionApplyView{waitStore: s, ctx: ctx, q: q}).RecordConflict(waitCommitConflict())
					return err
				})
				s.writeMu.Unlock()
				if err != nil {
					t.Fatal(err)
				}
			}
			before, _ := s.DecisionWaitVersion(ctx)
			if scenario == "status_uncertain_commit" || scenario == "conflict_noop_uncertain_commit" {
				fault.mode.Store(1)
			}
			s.writeMu.Lock()
			err := s.inTxDB(ctx, "ordinary outer transaction", func(q *gen.Queries, db gen.DBTX) error {
				err := s.inTxDB(projectionContext(ctx, q, db), "nested transaction", func(nested *gen.Queries, db gen.DBTX) error {
					if scenario == "conflict_rollback" || scenario == "conflict_noop_uncertain_commit" {
						_, err := (&sqlDecisionApplyView{waitStore: s, ctx: ctx, q: nested}).RecordConflict(waitCommitConflict())
						return err
					}
					_, err := db.ExecContext(ctx, `INSERT INTO status_proof(value) VALUES(1)`)
					return err
				})
				if err != nil {
					return err
				}
				current := s.decisionWaitVersion()
				if current.State.Epoch != before.State.Epoch || current.State.Revision != before.State.Revision || len(s.decisionWait.transactions) != 1 {
					t.Error("nested transaction published state before the outer outcome")
				}
				if scenario == "status_rollback" || scenario == "conflict_rollback" {
					return errWaitCommitOutcome
				}
				return nil
			})
			s.writeMu.Unlock()
			if (err != nil) != (scenario != "status_commit") {
				t.Fatalf("transaction error=%v scenario=%s", err, scenario)
			}
			after, _ := s.DecisionWaitVersion(ctx)
			var statusRows, conflictRows int
			if err := s.readDB.QueryRow(`SELECT COUNT(*) FROM status_proof`).Scan(&statusRows); err != nil {
				t.Fatal(err)
			}
			if err := s.readDB.QueryRow(`SELECT COUNT(*) FROM decision_sync_conflicts`).Scan(&conflictRows); err != nil {
				t.Fatal(err)
			}
			wantStatus, wantConflicts := 0, 0
			if scenario == "status_commit" || scenario == "status_uncertain_commit" {
				wantStatus = 1
			}
			if scenario == "conflict_noop_uncertain_commit" {
				wantConflicts = 1
			}
			if statusRows != wantStatus || conflictRows != wantConflicts {
				t.Fatalf("outer database outcome changed: status rows=%d conflict rows=%d", statusRows, conflictRows)
			}
			if after.State.Epoch != before.State.Epoch || after.State.Revision != before.State.Revision || !after.Available || len(s.decisionWait.transactions) != 0 {
				t.Fatal("ordinary/no-op/known rollback transaction changed wait metadata")
			}
			select {
			case <-before.Invalidated:
				t.Fatal("ordinary/no-op/known rollback transaction woke waits")
			default:
			}
		})
	}
}

func TestDecisionWaitShutdownJoinsOuterTransaction(t *testing.T) {
	s, _ := newWaitCommitStore(t)
	ctx := context.Background()
	before, _ := s.DecisionWaitVersion(ctx)
	entered, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	committed := make(chan error, 1)
	go func() {
		s.writeMu.Lock()
		defer s.writeMu.Unlock()
		committed <- s.inTx(ctx, "shutdown outer transaction", func(q *gen.Queries) error {
			_, err := (&sqlDecisionApplyView{waitStore: s, ctx: ctx, q: q}).RecordConflict(waitCommitConflict())
			close(entered)
			<-release
			return err
		})
	}()
	<-entered
	closed := make(chan error, 1)
	go func() { closed <- s.Close() }()
	select {
	case <-closed:
		t.Fatal("shutdown crossed an active outer writer")
	case <-time.After(20 * time.Millisecond):
	}
	select {
	case <-before.Invalidated:
		t.Fatal("uncommitted writer invalidated history before shutdown could acquire ownership")
	default:
	}
	close(release)
	for _, done := range []<-chan error{committed, closed} {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("shutdown did not join the outer writer")
		}
	}
	after, _ := s.DecisionWaitVersion(ctx)
	if after.Available || len(s.decisionWait.transactions) != 0 {
		t.Fatal("shutdown retained ownership or transaction metadata")
	}
	select {
	case <-before.Invalidated:
	default:
		t.Fatal("shutdown left old held waits asleep")
	}
}
