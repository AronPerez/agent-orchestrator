package decisionsync_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync/ledgertest"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

type queuedSuccessRemote struct {
	decisionsync.Remote
	holdAt   int64
	waits    atomic.Int64
	full     atomic.Int64
	held     chan struct{}
	fail     chan struct{}
	reopened chan struct{}
}

func (r *queuedSuccessRemote) Exchange(ctx context.Context, req decisionsync.ExchangeRequest) (decisionsync.ExchangeResponse, error) {
	if req.WaitSeconds == 0 {
		r.full.Add(1)
		return r.Remote.Exchange(ctx, req)
	}
	n := r.waits.Add(1)
	if n == r.holdAt {
		close(r.held)
		select {
		case <-r.fail:
			return decisionsync.ExchangeResponse{}, &decisionsync.RemoteError{Code: decisionsync.ErrorUnreachable}
		case <-ctx.Done():
			return decisionsync.ExchangeResponse{}, ctx.Err()
		}
	}
	if n == r.holdAt+1 {
		close(r.reopened)
	}
	return r.Remote.Exchange(ctx, req)
}

func TestDecisionWaitKeepsSuccessQueuedDuringFailedWait(t *testing.T) {
	for _, trigger := range []string{"local_poke", "idle"} {
		t.Run(trigger, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			local, peer := sqlitetest.MustOpen(t), sqlitetest.MustOpen(t)
			local.SetDecisionWaitAvailable(true)
			peer.SetDecisionWaitAvailable(true)
			if _, err := peer.ApplyDecisionEntries(ctx, "h_seed", ledgertest.RepairFork("h_peer", 1, 1, "dec_signal"), t0); err != nil {
				t.Fatal(err)
			}
			if err := local.UpsertDecisionSyncPeer(ctx, domain.DecisionSyncPeer{HostID: "h_peer", Direction: domain.DecisionSyncOutbound, CreatedAt: t0}); err != nil {
				t.Fatal(err)
			}
			clock := newFakeClock()
			server := decisionsync.NewServer(decisionsync.ServerDeps{Ledger: peer, HostID: "h_peer", Now: clock.Now, After: clock.After})
			remote := &queuedSuccessRemote{Remote: &waitDirectRemote{server: server, caller: "h_local"}, holdAt: 1, held: make(chan struct{}), fail: make(chan struct{}), reopened: make(chan struct{})}
			if trigger == "idle" {
				remote.holdAt = 3
			}
			scheduler := decisionsync.NewScheduler(decisionsync.SchedulerDeps{
				Engine: decisionsync.NewEngine(decisionsync.EngineDeps{Ledger: local, HostID: "h_local", Now: clock.Now}),
				Links:  staticLinks{{HostID: "h_peer"}}, Store: local, Remote: func(decisionsync.StoredPeer) decisionsync.Remote { return remote },
				Now: clock.Now, After: clock.After, Rand: func() float64 { return .5 },
			})
			done := scheduler.Start(ctx)
			defer func() {
				cancel()
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					t.Error("scheduler did not stop")
				}
			}()
			timerAt := func(offset time.Duration) bool {
				clock.mu.Lock()
				defer clock.mu.Unlock()
				for _, timer := range clock.timers {
					if timer.at.Equal(t0.Add(offset)) {
						return true
					}
				}
				return false
			}
			waitProofUntil(t, func() bool { return remote.waits.Load() >= 1 && timerAt(time.Minute) })
			if trigger == "idle" {
				for _, at := range []time.Duration{25 * time.Second, 50 * time.Second} {
					waitProofUntil(t, func() bool { return timerAt(at) })
					clock.Advance(25 * time.Second)
				}
			}
			select {
			case <-remote.held:
			case <-time.After(3 * time.Second):
				t.Fatal("no waiting exchange in flight")
			}
			if trigger == "local_poke" {
				scheduler.Poke("")
				waitProofUntil(t, func() bool { return timerAt(time.Second) })
				clock.Advance(time.Second)
			} else {
				clock.Advance(10 * time.Second)
			}
			waitProofUntil(t, func() bool {
				status, found, err := local.GetDecisionSyncPeer(ctx, "h_peer")
				return err == nil && found && status.LastSuccessAt.Equal(clock.Now()) && remote.full.Load() == 2
			})
			close(remote.fail)
			select {
			case <-remote.reopened:
			case <-time.After(2 * time.Second):
				t.Fatalf("queued %s sync success was discarded; no wait reopened at fake %s", trigger, clock.Now().Sub(t0))
			}
			answerAt := clock.Now()
			answer := ledgertest.Received("h_peer", 2, "dec_signal", domain.DecisionKindAnswered, `{"choice":"A","option":1,"note":"synthetic queued-success answer"}`)
			if _, err := peer.ApplyDecisionEntries(ctx, "h_seed", []domain.DecisionEntry{answer}, answerAt); err != nil {
				t.Fatal(err)
			}
			server.Changed()
			waitProofUntil(t, func() bool {
				vector, err := local.DecisionVector(ctx)
				return err == nil && vector["h_peer"] == 2
			})
			if !clock.Now().Equal(answerAt) || remote.full.Load() != 2 {
				t.Fatal("answer needed another timer or full sync")
			}
			t.Logf("%s sync succeeded during held wait; transient error reopened wait at fake %s; new peer answer arrived without clock advance or a third full sync", trigger, answerAt.Sub(t0))
		})
	}
}
