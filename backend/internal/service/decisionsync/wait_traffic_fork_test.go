package decisionsync_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync/ledgertest"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

type heldWaitRemote struct {
	decisionsync.Remote
	peer                    *sqlite.Store
	clock                   *fakeClock
	mu                      sync.Mutex
	waits, full, duplicates []time.Duration
}

type waitDirectRemote struct {
	server *decisionsync.Server
	caller string
}

func (r *waitDirectRemote) Exchange(ctx context.Context, req decisionsync.ExchangeRequest) (decisionsync.ExchangeResponse, error) {
	return r.server.Exchange(ctx, r.caller, req)
}
func (r *waitDirectRemote) Push(ctx context.Context, req decisionsync.PushRequest) (decisionsync.PushResponse, error) {
	return r.server.Push(ctx, r.caller, req)
}
func (r *waitDirectRemote) OriginIDs(ctx context.Context, req decisionsync.OriginIDsRequest) (decisionsync.OriginIDsResponse, error) {
	return r.server.OriginIDs(ctx, r.caller, req)
}

func (r *heldWaitRemote) Exchange(ctx context.Context, req decisionsync.ExchangeRequest) (decisionsync.ExchangeResponse, error) {
	r.mu.Lock()
	if req.WaitSeconds > 0 {
		r.waits = append(r.waits, r.clock.Now().Sub(t0))
	} else {
		r.full = append(r.full, r.clock.Now().Sub(t0))
	}
	r.mu.Unlock()
	resp, err := r.Remote.Exchange(ctx, req)
	if req.WaitSeconds > 0 && len(resp.Entries) > 0 && resp.Entries[0].Origin == "h_x" {
		r.mu.Lock()
		r.duplicates = append(r.duplicates, r.clock.Now().Sub(t0))
		r.mu.Unlock()
	}
	return resp, err
}

func (r *heldWaitRemote) Push(ctx context.Context, _ decisionsync.PushRequest) (decisionsync.PushResponse, error) {
	heads, err := r.peer.DecisionHeads(ctx)
	return decisionsync.PushResponse{Have: heads.Vector(), Heads: heads}, err
}

func waitProofUntil(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("synthetic wait proof did not reach its checkpoint")
}

func newArchivedWaitStores(t *testing.T, through int64) (*sqlite.Store, *sqlite.Store) {
	t.Helper()
	ctx := context.Background()
	local, peer := sqlitetest.MustOpen(t), sqlitetest.MustOpen(t)
	initial := ledgertest.ReceivedRun("h_x", 1, 1, "dec_shared")
	fork := ledgertest.RepairFork("h_x", 2, through, "dec_fork")
	entries := append(initial, fork...)
	for _, store := range []*sqlite.Store{local, peer} {
		if _, err := store.ApplyDecisionEntries(ctx, "h_source", entries, t0); err != nil {
			t.Fatal(err)
		}
		store.SetDecisionWaitAvailable(true)
	}
	plan := domain.DecisionRepairPlan{RepairID: "rep_wait", Origin: "h_x", FromSeq: 2, NewOrigin: "h_y", StagedThrough: through}
	for _, entry := range fork {
		plan.ForkIDs = append(plan.ForkIDs, entry.ID)
	}
	n := 0
	if _, err := local.ReissueDecisionFork(ctx, plan, func() string { n++; return fmt.Sprintf("dent_reissued_%d", n) }, t0.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if complete, err := local.ArchiveDecisionFork(ctx, plan.RepairID, t0.Add(time.Hour)); err != nil || !complete {
		t.Fatalf("archive=%v, %v", complete, err)
	}
	return local, peer
}

func TestDecisionWaitPersistentDuplicatesAndLateAnswers(t *testing.T) {
	for _, answers := range []bool{false, true} {
		t.Run(map[bool]string{false: "traffic_120s", true: "during_after_and_long_quiet"}[answers], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			local, peer := newArchivedWaitStores(t, 4)
			if err := local.UpsertDecisionSyncPeer(ctx, domain.DecisionSyncPeer{HostID: "h_peer", Direction: domain.DecisionSyncOutbound, CreatedAt: t0}); err != nil {
				t.Fatal(err)
			}
			start, err := local.LatestSeq(ctx)
			if err != nil {
				t.Fatal(err)
			}
			clock := newFakeClock()
			server := decisionsync.NewServer(decisionsync.ServerDeps{Ledger: peer, HostID: "h_peer", Now: clock.Now, After: clock.After})
			remote := &heldWaitRemote{Remote: &waitDirectRemote{server: server, caller: "h_y"}, peer: peer, clock: clock}
			scheduler := decisionsync.NewScheduler(decisionsync.SchedulerDeps{
				Engine: decisionsync.NewEngine(decisionsync.EngineDeps{Ledger: local, HostID: "h_y", Now: clock.Now}),
				Links:  staticLinks{{HostID: "h_peer"}}, Store: local,
				Remote: func(decisionsync.StoredPeer) decisionsync.Remote { return remote },
				Now:    clock.Now, After: clock.After, Rand: func() float64 { return .5 }, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			})
			done := scheduler.Start(ctx)
			defer func() {
				cancel()
				select {
				case <-done:
				case <-time.After(4 * time.Second):
					t.Fatal("wait did not cancel")
				}
			}()
			waitProofUntil(t, func() bool { remote.mu.Lock(); defer remote.mu.Unlock(); return len(remote.waits) >= 2 })
			nextAnswer := int64(0)
			for second := 0; second <= 120; second++ {
				if answers && (second == 0 || second == 2 || second == 90) {
					nextAnswer++
					entry := ledgertest.Received("h_peer", nextAnswer, "dec_fork", domain.DecisionKindAnswered, `{"choice":"A","option":1,"note":"synthetic new answer"}`)
					if _, err := peer.ApplyDecisionEntries(ctx, "h_source", []domain.DecisionEntry{entry}, clock.Now()); err != nil {
						t.Fatal(err)
					}
					server.Changed()
					waitProofUntil(t, func() bool { v, err := local.DecisionVector(ctx); return err == nil && v["h_peer"] == nextAnswer })
					t.Logf("new answer at t=%ds received without advancing fake time", second)
				}
				if second == 0 || second == 1 || second == 61 || second == 120 {
					wantFull := 1
					if second >= 1 {
						wantFull = 2
					}
					if second >= 61 {
						wantFull = 3
					}
					waitProofUntil(t, func() bool {
						events, err := local.EventsAfter(ctx, start, 1000)
						n := 0
						for _, e := range events {
							if e.Type == "decision_sync_updated" {
								n++
							}
						}
						return err == nil && n >= wantFull
					})
					if second != 120 {
						waitProofUntil(t, func() bool {
							clock.mu.Lock()
							defer clock.mu.Unlock()
							idle, poke := false, second != 0
							for _, timer := range clock.timers {
								idle = idle || timer.at.Equal(clock.now.Add(time.Minute))
								poke = poke || timer.at.Equal(clock.now.Add(time.Second))
							}
							return idle && poke
						})
					}
				}
				if second < 120 {
					clock.Advance(time.Second)
					time.Sleep(2 * time.Millisecond)
				}
			}
			events, err := local.EventsAfter(ctx, start, 1000)
			if err != nil {
				t.Fatal(err)
			}
			writes := 0
			for _, e := range events {
				if e.Type == "decision_sync_updated" {
					writes++
				}
			}
			remote.mu.Lock()
			defer remote.mu.Unlock()
			t.Logf("120s waits=%d duplicate_pages=%d full_syncs=%d committed_status_writes_and_CDC=%d; waits=%v syncs=%v", len(remote.waits), len(remote.duplicates), len(remote.full), writes, remote.waits, remote.full)
			if len(remote.duplicates) != 1 || len(remote.full) != 3 || writes != 3 {
				t.Fatal("unchanged archived page caused repeated recovery traffic")
			}
			maxWaits := 6
			if answers {
				maxWaits = 9
			}
			if len(remote.waits) > maxWaits {
				t.Fatal("duplicate-driven wait retry")
			}
			heads, err := local.DecisionHeads(ctx)
			if err != nil || heads["h_x"].Seq != 1 {
				t.Fatal("wait acknowledgement changed actual repaired heads")
			}
		})
	}
}

func TestDecisionWaitYieldsAcrossDuplicatePages(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	local, peer := newArchivedWaitStores(t, 22)
	clock := newFakeClock()
	server := decisionsync.NewServer(decisionsync.ServerDeps{Ledger: peer, HostID: "h_peer", PageEntries: 2, Now: clock.Now, After: clock.After})
	remote := &heldWaitRemote{Remote: &waitDirectRemote{server: server, caller: "h_y"}, peer: peer, clock: clock}
	scheduler := decisionsync.NewScheduler(decisionsync.SchedulerDeps{Engine: decisionsync.NewEngine(decisionsync.EngineDeps{Ledger: local, HostID: "h_y"}), Links: staticLinks{{HostID: "h_peer"}}, Remote: func(decisionsync.StoredPeer) decisionsync.Remote { return remote }, Now: clock.Now, After: clock.After, Rand: func() float64 { return .5 }})
	done := scheduler.Start(ctx)
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("paged wait did not cancel")
		}
	}()
	waitProofUntil(t, func() bool { remote.mu.Lock(); defer remote.mu.Unlock(); return len(remote.waits) == 8 })
	waitProofUntil(t, func() bool {
		return len(slices.DeleteFunc(clock.Asked(), func(d time.Duration) bool { return d != time.Second })) == 2
	})
	time.Sleep(10 * time.Millisecond)
	remote.mu.Lock()
	before := len(remote.waits)
	remote.mu.Unlock()
	if before != 8 {
		t.Fatalf("unbounded page burst=%d", before)
	}
	clock.Advance(time.Second)
	waitProofUntil(t, func() bool {
		remote.mu.Lock()
		defer remote.mu.Unlock()
		return len(remote.waits) == 12 && len(remote.full) == 2
	})
	entry := ledgertest.Received("h_peer", 1, "dec_fork", domain.DecisionKindAnswered, `{"choice":"A","option":1}`)
	if _, err := peer.ApplyDecisionEntries(ctx, "h_source", []domain.DecisionEntry{entry}, clock.Now()); err != nil {
		t.Fatal(err)
	}
	server.Changed()
	waitProofUntil(t, func() bool { v, err := local.DecisionVector(ctx); return err == nil && v["h_peer"] == 1 })
	remote.mu.Lock()
	defer remote.mu.Unlock()
	if len(remote.duplicates) != 11 || len(remote.full) != 2 {
		t.Fatalf("paged recovery duplicated: pages=%d syncs=%d", len(remote.duplicates), len(remote.full))
	}
	t.Logf("21 archived entries crossed 11 pages; yielded after 8; one recovery; mixed answer received at fake t=%s", clock.Now().Sub(t0))
}
