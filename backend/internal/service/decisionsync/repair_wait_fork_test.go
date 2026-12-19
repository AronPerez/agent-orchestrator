package decisionsync_test

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync/ledgertest"
)

func repairedWaitPair(t *testing.T) (*machine, *machine) {
	t.Helper()
	f := newForkedFleet(t, false)
	peer := newMachine("h_peer", fixedNow(t0))
	peer.ledger.NoRepairs = true
	if _, err := peer.ledger.ApplyDecisionEntries(context.Background(), f.c.ledger.HostID, f.c.ledger.Entries(), t0); err != nil {
		t.Fatal(err)
	}
	env, _ := stageRepair(t, f.c, f.b, f.d)
	rec, err := env.resume(t, f.c.ledger, nil)
	if err != nil {
		t.Fatal(err)
	}
	return restartAs(f.c, rec.Plan.NewOrigin), peer
}

func TestWaitAfterRepairRestsOnDuplicates(t *testing.T) {
	local, peer := repairedWaitPair(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	before := local.ledger.CallsJSON()
	for i := 0; i < 3; i++ {
		result, err := local.engine.Wait(ctx, peer.ledger.HostID, local.remoteTo(peer), decisionsync.MaxWaitSeconds)
		if err != nil {
			t.Fatal(err)
		}
		if result.Pulled != 0 || !result.Empty || !result.More {
			t.Fatalf("duplicate repair reply %d = %+v, want empty with full-sync follow-up", i+1, result)
		}
	}
	if local.ledger.CallsJSON() != before {
		t.Fatal("duplicate repair replies changed the calls")
	}
	peer.ledger.Append(ledgertest.Answer("dec_b2", 1, "fresh answer"), t0.Add(2*time.Hour))
	result, err := local.engine.Wait(ctx, peer.ledger.HostID, local.remoteTo(peer), decisionsync.MaxWaitSeconds)
	if err != nil || result.Pulled != 1 || result.Empty || result.More {
		t.Fatalf("fresh answer with repair duplicates = %+v, %v", result, err)
	}
	if got := local.ledger.Calls()["dec_b2"]; got.Option != 1 || got.Note != "fresh answer" {
		t.Fatalf("fresh answer = %+v", got)
	}
}

type repairWaitRemote struct {
	decisionsync.Remote
	waits     atomic.Int64
	exchanges atomic.Int64
	skipFirst bool
}

func (r *repairWaitRemote) Exchange(ctx context.Context, req decisionsync.ExchangeRequest) (decisionsync.ExchangeResponse, error) {
	if req.WaitSeconds > 0 {
		if r.waits.Add(1) > 1 {
			<-ctx.Done()
			return decisionsync.ExchangeResponse{}, ctx.Err()
		}
	} else {
		r.exchanges.Add(1)
	}
	resp, err := r.Remote.Exchange(ctx, req)
	if req.WaitSeconds > 0 && r.skipFirst && len(resp.Entries) > 0 {
		resp.Entries = resp.Entries[1:]
	}
	return resp, err
}

func TestSchedulerAfterRepairCoalescesDuplicateFollowUp(t *testing.T) {
	local, peer := repairedWaitPair(t)
	clock := newFakeClock()
	remote := &repairWaitRemote{Remote: local.remoteTo(peer)}
	sched := decisionsync.NewScheduler(decisionsync.SchedulerDeps{
		Engine: local.engine, Links: staticLinks{{HostID: peer.ledger.HostID}},
		Remote: func(decisionsync.StoredPeer) decisionsync.Remote { return remote },
		Now:    clock.Now, After: clock.After, Rand: func() float64 { return 0.5 },
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := sched.Start(ctx)
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("scheduler did not stop")
		}
	})
	asked := clock.waitAsked(t, 3)
	if len(asked) != 3 || slices.Index(asked, time.Second) < 0 {
		t.Fatalf("timers = %v, want one coalesced second and two idle minutes", asked)
	}
	minutes := 0
	for _, d := range asked {
		if d == time.Minute {
			minutes++
		}
	}
	if minutes != 2 || remote.waits.Load() != 1 || remote.exchanges.Load() != 1 {
		t.Fatalf("timers = %v, waits = %d, exchanges = %d, want a rested wait and one startup sync", asked, remote.waits.Load(), remote.exchanges.Load())
	}
	peer.ledger.Append(ledgertest.Answer("dec_b2", 1, "prompt follow-up"), t0.Add(2*time.Hour))
	for i := 0; i < 10; i++ {
		sched.Poke("")
	}
	clock.Advance(time.Second)
	clock.waitAsked(t, 4)
	if got := local.ledger.Calls()["dec_b2"]; got.Option != 1 || got.Note != "prompt follow-up" {
		t.Fatalf("answer after one fake second = %+v", got)
	}
	if remote.waits.Load() != 1 || remote.exchanges.Load() != 2 {
		t.Fatalf("waits = %d, exchanges = %d, want one wait and two syncs", remote.waits.Load(), remote.exchanges.Load())
	}
}

func TestWaitGapStillRequestsFullSync(t *testing.T) {
	local, peer := newMachine("h_local", fixedNow(t0)), newMachine("h_peer", fixedNow(t0))
	appendN(peer, 2, "dec_gap")
	remote := &repairWaitRemote{Remote: local.remoteTo(peer), skipFirst: true}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	result, err := local.engine.Wait(ctx, peer.ledger.HostID, remote, decisionsync.MaxWaitSeconds)
	if err != nil || result.Pulled != 0 || !result.Empty || !result.More {
		t.Fatalf("gap reply = %+v, %v, want empty with full-sync follow-up", result, err)
	}
	out, err := local.engine.Sync(ctx, peer.ledger.HostID, remote)
	if err != nil || out.Pulled != 2 || len(out.Gaps) != 0 || !out.InSync {
		t.Fatalf("gap recovery = %+v, %v", out, err)
	}
	if len(local.ledger.Entries()) != 2 {
		t.Fatal("full sync did not recover both entries")
	}
	if !slices.EqualFunc(local.ledger.Entries(), peer.ledger.Entries(), domain.SameDecisionEntry) {
		t.Fatal("gap recovery changed the entries")
	}
}
