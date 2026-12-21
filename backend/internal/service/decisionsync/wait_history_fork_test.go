package decisionsync_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync/ledgertest"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func waitAcknowledgement(page decisionsync.ExchangeResponse, base int64) *domain.DecisionWaitState {
	state := *page.WaitState
	state.After = map[string]domain.DecisionWaitCheckpoint{}
	for _, e := range page.Entries {
		state.After[e.Origin] = domain.DecisionWaitCheckpoint{Base: base, Seq: e.OriginSeq, ID: e.ID}
	}
	return &state
}

func TestDecisionWaitHistoryInvalidationAndRestart(t *testing.T) {
	for _, change := range []string{"conflict", "archive", "ownership", "cancel", "stop"} {
		t.Run(change, func(t *testing.T) {
			local, peer := newArchivedWaitStores(t, 4)
			clock := newFakeClock()
			server := decisionsync.NewServer(decisionsync.ServerDeps{Ledger: peer, HostID: "h_peer", Now: clock.Now, After: clock.After})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			heads, _ := local.DecisionHeads(ctx)
			req := decisionsync.ExchangeRequest{Protocol: 2, HostID: "h_y", Have: heads.Vector(), Heads: heads}
			page, err := server.Exchange(ctx, "h_y", req)
			if err != nil || len(page.Entries) != 3 {
				t.Fatalf("page=%+v err=%v", page, err)
			}
			req.WaitAfter, req.WaitSeconds = waitAcknowledgement(page, 1), 25
			done := make(chan error, 1)
			go func() { _, err := server.Exchange(ctx, "h_y", req); done <- err }()
			waitProofUntil(t, func() bool { return len(clock.Asked()) == 1 })
			switch change {
			case "conflict":
				if _, err := peer.CheckDecisionHeads(ctx, "h_other", domain.DecisionHeads{"h_x": {Seq: 2, ID: "dent_changed"}}, t0); err != nil {
					t.Fatal(err)
				}
			case "archive":
				fork := ledgertest.RepairFork("h_x", 2, 4, "dec_fork")
				entries := ledgertest.RepairEntries(t, "rep_mid_wait", fork, "h_z", 0)
				if _, err := peer.ApplyDecisionEntries(ctx, "h_source", entries, t0); err != nil {
					t.Fatal(err)
				}
			case "ownership":
				peer.SetDecisionWaitAvailable(false)
			case "cancel":
				cancel()
			case "stop":
				server.Stop()
			}
			select {
			case err := <-done:
				want := decisionsync.ErrWaitHistoryReset
				if change == "ownership" || change == "stop" {
					want = decisionsync.ErrWaitUnavailable
				}
				if change == "cancel" {
					want = context.Canceled
				}
				if !errors.Is(err, want) {
					t.Fatalf("held wait err=%v want=%v", err, want)
				}
			case <-time.After(4 * time.Second):
				t.Fatal("history invalidation lost its wake")
			}
		})
	}
	t.Run("same_tail_interior_restore", func(t *testing.T) {
		ctx := context.Background()
		dir := t.TempDir()
		peer := sqlitetest.MustOpenAt(t, dir)
		peer.SetDecisionWaitAvailable(true)
		entries := ledgertest.ReceivedRun("h_x", 1, 4, "dec_restore")
		if _, err := peer.ApplyDecisionEntries(ctx, "h_source", entries, t0); err != nil {
			t.Fatal(err)
		}
		server := decisionsync.NewServer(decisionsync.ServerDeps{Ledger: peer, HostID: "h_peer"})
		req := decisionsync.ExchangeRequest{Protocol: 2, HostID: "h_local", Have: domain.DecisionVector{"h_x": 1}}
		page, err := server.Exchange(ctx, "h_local", req)
		if err != nil {
			t.Fatal(err)
		}
		req.WaitAfter = waitAcknowledgement(page, 1)
		if err := peer.Close(); err != nil {
			t.Fatal(err)
		}
		raw, err := sql.Open("sqlite", filepath.Join(dir, "ao.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.Exec(`UPDATE decision_entries SET id='dent_restored_answer',kind='answered',payload='{"choice":"A","option":1}' WHERE origin='h_x' AND origin_seq=2`); err != nil {
			t.Fatal(err)
		}
		if err := raw.Close(); err != nil {
			t.Fatal(err)
		}
		reopened, err := sqlite.OpenPreMigrated(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer reopened.Close()
		reopened.SetDecisionWaitAvailable(true)
		server = decisionsync.NewServer(decisionsync.ServerDeps{Ledger: reopened, HostID: "h_peer"})
		if _, err := server.Exchange(ctx, "h_local", req); !errors.Is(err, decisionsync.ErrWaitHistoryReset) {
			t.Fatalf("restored same-tail history accepted old ack: %v", err)
		}
		req.WaitAfter = nil
		page, err = server.Exchange(ctx, "h_local", req)
		if err != nil || len(page.Entries) != 3 || page.Entries[0].ID != "dent_restored_answer" || page.Heads["h_x"].ID != entries[3].ID {
			t.Fatalf("truthful retry missed changed interior: %+v %v", page, err)
		}
	})
}

type interruptedReadLedger struct {
	*sqlite.Store
	db        *sql.DB
	interrupt func()
}

func (l interruptedReadLedger) DecisionWaitPage(ctx context.Context, _ string, _ domain.DecisionVector, _ domain.DecisionHeads, _ *domain.DecisionWaitState, _, _ int, _ time.Time) (domain.DecisionWaitSnapshot, error) {
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return domain.DecisionWaitSnapshot{}, err
	}
	l.interrupt()
	<-ctx.Done()
	for err = tx.Commit(); !errors.Is(err, sql.ErrTxDone); err = tx.Commit() {
		time.Sleep(time.Millisecond)
	}
	return domain.DecisionWaitSnapshot{}, err
}

func TestDecisionWaitInterruptedReadReportsOnlyTheCallersCancel(t *testing.T) {
	for _, tc := range []struct {
		name          string
		callerCancels bool
		want          error
	}{
		{"caller_cancels", true, context.Canceled},
		{"read_budget_expires", false, sql.ErrTxDone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "read.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ledger := interruptedReadLedger{Store: sqlitetest.MustOpen(t), db: db, interrupt: func() {
				if tc.callerCancels {
					cancel()
				}
			}}
			ledger.SetDecisionWaitAvailable(true)
			server := decisionsync.NewServer(decisionsync.ServerDeps{Ledger: ledger, HostID: "h_peer"})
			_, err = server.Exchange(ctx, "h_y", decisionsync.ExchangeRequest{Protocol: 2, HostID: "h_y", WaitSeconds: 25})
			if !errors.Is(err, tc.want) {
				t.Fatalf("interrupted read err=%v want=%v", err, tc.want)
			}
		})
	}
}

func TestDecisionWaitPagingAndCanonicalTimes(t *testing.T) {
	ctx := context.Background()
	local, peer := newArchivedWaitStores(t, 22)
	server := decisionsync.NewServer(decisionsync.ServerDeps{Ledger: peer, HostID: "h_peer", PageEntries: 2})
	heads, _ := local.DecisionHeads(ctx)
	req := decisionsync.ExchangeRequest{Protocol: 2, HostID: "h_y", Have: heads.Vector(), Heads: heads}
	total, pages := 0, 0
	for {
		resp, err := server.Exchange(ctx, "h_y", req)
		if err != nil {
			t.Fatal(err)
		}
		known, err := local.DecisionWaitKnown(ctx, resp.Entries)
		if err != nil {
			t.Fatal(err)
		}
		for i, e := range resp.Entries {
			if !known[i] {
				t.Fatal("archived page not held")
			}
			e.WrittenAt = e.WrittenAt.In(time.FixedZone("synthetic", 5*3600+30*60))
			same, err := local.DecisionWaitKnown(ctx, []domain.DecisionEntry{e})
			if err != nil || !same[0] {
				t.Fatal("canonical time changed proof")
			}
		}
		if req.WaitAfter == nil {
			req.WaitAfter = waitAcknowledgement(resp, 1)
		} else {
			for _, e := range resp.Entries {
				req.WaitAfter.After[e.Origin] = domain.DecisionWaitCheckpoint{Base: 1, Seq: e.OriginSeq, ID: e.ID}
			}
		}
		total += len(resp.Entries)
		pages++
		if !resp.More {
			break
		}
		if pages > 11 {
			t.Fatal("pagination made no bounded progress")
		}
	}
	if total != 21 || pages != 11 {
		t.Fatalf("total=%d pages=%d", total, pages)
	}
	if headsNow, _ := local.DecisionHeads(ctx); headsNow["h_x"].Seq != 1 {
		t.Fatal("paging changed real vector")
	}
	entry := ledgertest.Received("h_peer", 1, "dec_fork", domain.DecisionKindAnswered, `{"choice":"B","option":2}`)
	if _, err := peer.ApplyDecisionEntries(ctx, "h_source", []domain.DecisionEntry{entry}, t0); err != nil {
		t.Fatal(err)
	}
	resp, err := server.Exchange(ctx, "h_y", req)
	if err != nil || len(resp.Entries) != 1 || resp.Entries[0].ID != entry.ID {
		t.Fatalf("new origin hidden beyond duplicate pages: %+v %v", resp, err)
	}
}

func TestDecisionWaitTimestampMaintenanceKeepsWaitState(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store := sqlitetest.MustOpenAt(t, dir)
	store.SetDecisionWaitAvailable(true)
	entry := ledgertest.ReceivedRun("h_origin", 1, 1, "dec_synthetic")[0]
	if _, err := store.ApplyDecisionEntries(ctx, "h_source", []domain.DecisionEntry{entry}, t0); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", filepath.Join(dir, "ao.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	legacy := entry.WrittenAt.In(time.FixedZone("synthetic", 19800)).Format("2006-01-02 15:04:05.999999999 -0700 -0700")
	if _, err := raw.Exec(`UPDATE decision_entries SET written_at=? WHERE id=?`, legacy, entry.ID); err != nil {
		t.Fatal(err)
	}
	clock := newFakeClock()
	server := decisionsync.NewServer(decisionsync.ServerDeps{Ledger: store, HostID: "h_peer", Now: clock.Now, After: clock.After})
	req := decisionsync.ExchangeRequest{Protocol: 2, HostID: "h_local", Have: domain.DecisionVector{}}
	page, err := server.Exchange(ctx, "h_local", req)
	if err != nil || len(page.Entries) != 1 {
		t.Fatalf("legacy time page=%+v %v", page, err)
	}
	if !page.Entries[0].WrittenAt.Equal(entry.WrittenAt) || page.Entries[0].WrittenAt.Location() != time.UTC {
		t.Fatal("v2 page did not canonicalize legacy time")
	}
	known, err := store.DecisionWaitKnown(ctx, []domain.DecisionEntry{entry})
	if err != nil || !known[0] {
		t.Fatalf("legacy canonical proof=%v %v", known, err)
	}
	req.WaitAfter, req.WaitSeconds = waitAcknowledgement(page, 0), 25
	type result struct {
		page decisionsync.ExchangeResponse
		err  error
	}
	done := make(chan result, 1)
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { page, err := server.Exchange(waitCtx, "h_local", req); done <- result{page, err} }()
	waitProofUntil(t, func() bool { return len(clock.Asked()) == 1 })
	repaired := make(chan error, 1)
	store.StartTimestampRepair(func(ctx context.Context) error {
		_, err := raw.ExecContext(ctx, `UPDATE decision_entries SET written_at=? WHERE id=?`, entry.WrittenAt.UTC().String(), entry.ID)
		repaired <- err
		return err
	})
	if err := <-repaired; err != nil {
		t.Fatal(err)
	}
	server.Changed()
	clock.Advance(25 * time.Second)
	select {
	case result := <-done:
		if result.err != nil || len(result.page.Entries) != 0 || result.page.WaitState.Epoch != page.WaitState.Epoch || result.page.WaitState.Revision != page.WaitState.Revision || result.page.Heads[entry.Origin].WrittenAt.Location() != time.UTC {
			t.Fatalf("representation-only maintenance reset wait: %+v %v", result.page, result.err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("maintenance wait did not renew")
	}
}
