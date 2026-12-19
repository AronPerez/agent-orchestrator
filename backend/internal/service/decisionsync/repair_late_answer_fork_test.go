package decisionsync_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync/ledgertest"
)

func TestSchedulerAfterRepairReceivesAnswerAfterFollowUp(t *testing.T) {
	local, peer := repairedWaitPair(t)
	clock := newFakeClock()
	var fastTimers atomic.Int64
	retryArmed := make(chan struct{})
	applied := make(chan struct{}, 1)
	sched := decisionsync.NewScheduler(decisionsync.SchedulerDeps{
		Engine: decisionsync.NewEngine(decisionsync.EngineDeps{
			Ledger: local.ledger, HostID: local.ledger.HostID, Now: clock.Now,
			OnApplied: func(string, domain.DecisionApplyResult) {
				select {
				case applied <- struct{}{}:
				default:
				}
			},
		}),
		Links:  staticLinks{{HostID: peer.ledger.HostID}},
		Remote: func(decisionsync.StoredPeer) decisionsync.Remote { return local.remoteTo(peer) },
		Now:    clock.Now, Rand: func() float64 { return 0.5 },
		After: func(d time.Duration) <-chan time.Time {
			timer := clock.After(d)
			if d == time.Second && fastTimers.Add(1) == 2 {
				close(retryArmed)
			}
			return timer
		},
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
	clock.waitAsked(t, 3)
	clock.Advance(time.Second)
	clock.waitAsked(t, 4)
	peer.ledger.Append(ledgertest.Answer("dec_b2", 1, "after follow-up"), t0.Add(2*time.Hour))
	peer.server.Changed()
	select {
	case <-retryArmed:
	case <-time.After(time.Second):
		t.Fatal("successful follow-up left the late answer waiting for the idle minute")
	}
	clock.Advance(time.Second)
	select {
	case <-applied:
	case <-time.After(time.Second):
		t.Fatal("answer written after the follow-up was not received within the next fake second")
	}
	if got := local.ledger.Calls()["dec_b2"]; got.Option != 1 || got.Note != "after follow-up" {
		t.Fatalf("late answer = %+v", got)
	}
}
