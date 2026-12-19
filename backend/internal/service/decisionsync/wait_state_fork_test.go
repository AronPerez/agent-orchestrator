package decisionsync

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

type waitStateRemote struct {
	Remote
	exchange func(context.Context, ExchangeRequest) (ExchangeResponse, error)
}

func (r waitStateRemote) Exchange(ctx context.Context, req ExchangeRequest) (ExchangeResponse, error) {
	return r.exchange(ctx, req)
}

type waitStateLinks struct{ peer StoredPeer }

func (l waitStateLinks) Linked() []StoredPeer             { return []StoredPeer{l.peer} }
func (l waitStateLinks) Get(id string) (StoredPeer, bool) { return l.peer, id == l.peer.HostID }

func waitStateEventually(t *testing.T, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ready() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("wait state did not reach checkpoint")
}

func TestDecisionWaitNoProgressAndStaleHealthyAreBounded(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	local := sqlitetest.MustOpen(t)
	local.SetDecisionWaitAvailable(true)
	peer := StoredPeer{HostID: "h_peer"}
	var calls atomic.Int64
	remote := waitStateRemote{exchange: func(context.Context, ExchangeRequest) (ExchangeResponse, error) {
		calls.Add(1)
		return ExchangeResponse{}, ErrWaitHistoryReset
	}}
	s := NewScheduler(SchedulerDeps{Engine: NewEngine(EngineDeps{Ledger: local, HostID: "h_local"}), Links: waitStateLinks{peer}, Remote: func(StoredPeer) Remote { return remote }})
	w := &peerWorker{s: s, hostID: peer.HostID, waitState: &peerWaitState{peer: peer, capability: 2, successes: 1}, healthy: make(chan struct{}, 1), poke: make(chan struct{}, 1)}
	done := make(chan struct{})
	go func() { defer close(done); w.waitLoop(ctx) }()
	w.healthy <- struct{}{}
	waitStateEventually(t, func() bool { return calls.Load() == 2 })
	w.healthy <- struct{}{}
	time.Sleep(20 * time.Millisecond)
	if calls.Load() != 2 {
		t.Fatal("stale success restarted reset retries")
	}
	w.noteWaitSuccess()
	w.healthy <- struct{}{}
	waitStateEventually(t, func() bool { return calls.Load() == 4 })
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("reset wait ignored cancellation")
	}
}

func TestDecisionWaitGapRecoveryIsNotRepeated(t *testing.T) {
	ctx := context.Background()
	local := sqlitetest.MustOpen(t)
	local.SetDecisionWaitAvailable(true)
	entry := domain.DecisionEntry{ID: "dent_gap", Origin: "h_remote", OriginSeq: 2, Stamp: domain.DecisionStamp{WallMS: 1700000000000}, CallID: "dec_gap", Kind: "future_kind", Payload: json.RawMessage(`{}`), WrittenAt: time.Unix(1700000000, 0).UTC(), AuthorKind: domain.DecisionAuthorPerson}
	peer := StoredPeer{HostID: "h_peer"}
	remote := waitStateRemote{exchange: func(context.Context, ExchangeRequest) (ExchangeResponse, error) {
		return ExchangeResponse{Protocol: 2, HostID: peer.HostID, WaitState: &domain.DecisionWaitState{Epoch: "synthetic", Revision: 1}, Entries: []domain.DecisionEntry{entry}, Heads: domain.DecisionHeads{entry.Origin: {Seq: entry.OriginSeq, ID: entry.ID}}, More: true}, nil
	}}
	s := NewScheduler(SchedulerDeps{Engine: NewEngine(EngineDeps{Ledger: local, HostID: "h_local"}), Links: waitStateLinks{peer}, Remote: func(StoredPeer) Remote { return remote }})
	w := &peerWorker{s: s, hostID: peer.HostID, waitState: &peerWaitState{peer: peer, capability: 2}, poke: make(chan struct{}, 1)}
	w.waitVerifiedLoop(ctx)
	select {
	case <-w.poke:
	default:
		t.Fatal("first gap omitted recovery")
	}
	w.waitVerifiedLoop(ctx)
	select {
	case <-w.poke:
		t.Fatal("same gap scheduled another recovery")
	default:
	}
	heads, err := local.DecisionHeads(ctx)
	if err != nil || len(heads) != 0 {
		t.Fatal("gap advanced real history")
	}
}

func TestDecisionWaitDowngradeDiscardsSuppression(t *testing.T) {
	local := sqlitetest.MustOpen(t)
	local.SetDecisionWaitAvailable(true)
	peer := StoredPeer{HostID: "h_peer"}
	calls := 0
	remote := waitStateRemote{exchange: func(_ context.Context, req ExchangeRequest) (ExchangeResponse, error) {
		calls++
		if req.Protocol != 2 || req.WaitAfter != nil || len(req.Have) != 0 {
			t.Fatal("downgrade did not start from truthful history")
		}
		return ExchangeResponse{Protocol: 1, HostID: peer.HostID}, nil
	}}
	s := NewScheduler(SchedulerDeps{Engine: NewEngine(EngineDeps{Ledger: local, HostID: "h_local"}), Links: waitStateLinks{peer}, Remote: func(StoredPeer) Remote { return remote }})
	w := &peerWorker{s: s, hostID: peer.HostID, waitState: &peerWaitState{peer: peer, capability: 2}, poke: make(chan struct{}, 1)}
	w.waitVerifiedLoop(context.Background())
	if calls != 1 || w.waitCapability() != 1 {
		t.Fatal("downgrade retained capability")
	}
	for _, err := range []error{ErrWaitHistoryReset, ErrWaitStateInvalid, ErrWaitUnavailable, context.DeadlineExceeded, &RemoteError{Status: 400, APICode: "INVALID_JSON"}, &RemoteError{Status: 401, APICode: "DEVICE_REVOKED"}} {
		if decisionWaitUnsupported(err) {
			t.Fatalf("unsafe fallback for %v", err)
		}
	}
	if !errors.Is(decisionWaitRemoteError(&RemoteError{Status: 409, APICode: "DECISION_SYNC_WAIT_RESET"}), ErrWaitHistoryReset) {
		t.Fatal("reset was not classified")
	}
}

func TestDecisionWaitAcknowledgementBounds(t *testing.T) {
	for _, state := range []*domain.DecisionWaitState{{Epoch: "x", Revision: -1}, {Epoch: "x", After: map[string]domain.DecisionWaitCheckpoint{"h_x": {Base: 1, Seq: 1, ID: "dent_x"}}}, {Epoch: "x", After: map[string]domain.DecisionWaitCheckpoint{"h_x": {Base: -1, Seq: 2, ID: "dent_x"}}}} {
		if validateWaitState(state) == nil {
			t.Fatal("invalid acknowledgement accepted")
		}
	}
	state := &domain.DecisionWaitState{Epoch: "x", After: map[string]domain.DecisionWaitCheckpoint{}}
	for i := range 501 {
		state.After[string(rune(i+1))] = domain.DecisionWaitCheckpoint{Base: 0, Seq: 1, ID: "dent_x"}
	}
	if validateWaitState(state) == nil {
		t.Fatal("oversized acknowledgement accepted")
	}
	base := StoredPeer{HostID: "h_peer", URL: "http://synthetic", DeviceID: "device", Token: "synthetic"}
	for _, changed := range []StoredPeer{{HostID: base.HostID, URL: base.URL, DeviceID: base.DeviceID, Token: "replacement"}, {HostID: base.HostID, URL: "http://changed", DeviceID: base.DeviceID, Token: base.Token}, {HostID: base.HostID, URL: base.URL, DeviceID: "replacement", Token: base.Token}} {
		if sameDecisionWaitLink(base, changed) {
			t.Fatal("link generation change retained wait state")
		}
	}
}

func TestDecisionWaitQuickEmptyUsesIdleRest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	local := sqlitetest.MustOpen(t)
	local.SetDecisionWaitAvailable(true)
	peer := StoredPeer{HostID: "h_peer"}
	var calls atomic.Int64
	remote := waitStateRemote{exchange: func(context.Context, ExchangeRequest) (ExchangeResponse, error) {
		calls.Add(1)
		return ExchangeResponse{Protocol: 2, HostID: peer.HostID, WaitState: &domain.DecisionWaitState{Epoch: "synthetic"}}, nil
	}}
	timers := make(chan time.Duration, 1)
	s := NewScheduler(SchedulerDeps{Engine: NewEngine(EngineDeps{Ledger: local, HostID: "h_local"}), Links: waitStateLinks{peer}, Remote: func(StoredPeer) Remote { return remote }, After: func(d time.Duration) <-chan time.Time { timers <- d; return make(chan time.Time) }})
	w := &peerWorker{s: s, hostID: peer.HostID, waitState: &peerWaitState{peer: peer, capability: 2}, poke: make(chan struct{}, 1)}
	done := make(chan struct{})
	go func() { defer close(done); w.waitVerifiedLoop(ctx) }()
	select {
	case d := <-timers:
		if d != idleInterval || calls.Load() != 1 {
			t.Fatalf("quick empty timer=%v calls=%d", d, calls.Load())
		}
	case <-time.After(time.Second):
		t.Fatal("quick empty did not rest")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("idle rest ignored cancellation")
	}
}

func TestDecisionWaitLocalInvalidationDiscardsInFlightAcknowledgement(t *testing.T) {
	ctx := context.Background()
	local := sqlitetest.MustOpen(t)
	local.SetDecisionWaitAvailable(true)
	entry := domain.DecisionEntry{ID: "dent_new", Origin: "h_origin", OriginSeq: 1, Stamp: domain.DecisionStamp{WallMS: 1700000000000}, CallID: "dec_synthetic", Kind: "future_kind", Payload: json.RawMessage(`{}`), WrittenAt: time.Unix(1700000000, 0).UTC(), AuthorKind: domain.DecisionAuthorPerson}
	peer := StoredPeer{HostID: "h_peer"}
	calls := 0
	remote := waitStateRemote{exchange: func(ctx context.Context, req ExchangeRequest) (ExchangeResponse, error) {
		calls++
		resp := ExchangeResponse{Protocol: 2, HostID: peer.HostID, WaitState: &domain.DecisionWaitState{Epoch: "synthetic"}}
		switch calls {
		case 1:
			resp.Entries = []domain.DecisionEntry{entry}
		case 2:
			if req.WaitAfter == nil {
				t.Fatal("no held-wait state")
			}
			if _, err := local.CheckDecisionHeads(ctx, "h_other", domain.DecisionHeads{entry.Origin: {Seq: 1, ID: "dent_conflict"}}, time.Now()); err != nil {
				t.Fatal(err)
			}
		case 3:
			if req.WaitAfter != nil {
				t.Fatal("local invalidation reused in-flight acknowledgement")
			}
			return ExchangeResponse{}, ErrWaitUnavailable
		default:
			t.Fatal("local invalidation retried without bound")
		}
		return resp, nil
	}}
	s := NewScheduler(SchedulerDeps{Engine: NewEngine(EngineDeps{Ledger: local, HostID: "h_local"}), Links: waitStateLinks{peer}, Remote: func(StoredPeer) Remote { return remote }})
	w := &peerWorker{s: s, hostID: peer.HostID, waitState: &peerWaitState{peer: peer, capability: 2}, poke: make(chan struct{}, 1)}
	w.waitVerifiedLoop(ctx)
	if calls != 3 {
		t.Fatalf("calls=%d want=3", calls)
	}
}

type waitGenerationLinks struct{ peer atomic.Pointer[StoredPeer] }

func (l *waitGenerationLinks) Linked() []StoredPeer { return []StoredPeer{*l.peer.Load()} }
func (l *waitGenerationLinks) Get(id string) (StoredPeer, bool) {
	peer := *l.peer.Load()
	return peer, id == peer.HostID
}

func TestDecisionWaitSameHostRelinkCreatesNewCapabilityState(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	local := sqlitetest.MustOpen(t)
	local.SetDecisionWaitAvailable(true)
	links := &waitGenerationLinks{}
	links.peer.Store(&StoredPeer{HostID: "h_peer", URL: "http://synthetic", Token: "first"})
	var probes, waits, stopped atomic.Int64
	remote := waitStateRemote{exchange: func(ctx context.Context, req ExchangeRequest) (ExchangeResponse, error) {
		if req.WaitSeconds > 0 {
			waits.Add(1)
			<-ctx.Done()
			stopped.Add(1)
			return ExchangeResponse{}, ctx.Err()
		}
		if req.Protocol == 2 {
			probes.Add(1)
		}
		return ExchangeResponse{Protocol: 1, HostID: "h_peer"}, nil
	}}
	s := NewScheduler(SchedulerDeps{Engine: NewEngine(EngineDeps{Ledger: local, HostID: "h_local"}), Links: links, Remote: func(StoredPeer) Remote { return remote }})
	done := s.Start(ctx)
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("relinked worker did not stop")
		}
	}()
	waitStateEventually(t, func() bool { return waits.Load() == 1 })
	links.peer.Store(&StoredPeer{HostID: "h_peer", URL: "http://synthetic", Token: "replacement"})
	s.Refresh()
	waitStateEventually(t, func() bool { return waits.Load() == 2 && stopped.Load() == 1 })
	if probes.Load() != 2 {
		t.Fatal("same-host relink retained old capability")
	}
}

func TestDecisionWaitRecoverySurvivesWaitFailure(t *testing.T) {
	ctx := context.Background()
	local := sqlitetest.MustOpen(t)
	local.SetDecisionWaitAvailable(true)
	at := time.Unix(1700000000, 0).UTC()
	entry := domain.DecisionEntry{ID: "dent_duplicate", Origin: "h_origin", OriginSeq: 2, Stamp: domain.DecisionStamp{WallMS: at.UnixMilli()}, CallID: "dec_synthetic", Kind: "future_kind", Payload: json.RawMessage(`{}`), WrittenAt: at, AuthorKind: domain.DecisionAuthorPerson}
	prefix := entry
	prefix.ID, prefix.OriginSeq = "dent_prefix", 1
	if _, err := local.ApplyDecisionEntries(ctx, "h_source", []domain.DecisionEntry{prefix, entry}, at); err != nil {
		t.Fatal(err)
	}
	plan := domain.DecisionRepairPlan{RepairID: "rep_synthetic", Origin: entry.Origin, FromSeq: 2, NewOrigin: "h_local", ForkIDs: []string{entry.ID}, StagedThrough: 2}
	n := 0
	if _, err := local.ReissueDecisionFork(ctx, plan, func() string { n++; return fmt.Sprintf("dent_reissued_%d", n) }, at); err != nil {
		t.Fatal(err)
	}
	if done, err := local.ArchiveDecisionFork(ctx, plan.RepairID, at); err != nil || !done {
		t.Fatalf("archive=%v %v", done, err)
	}
	peer := StoredPeer{HostID: "h_peer"}
	remote := waitStateRemote{exchange: func(_ context.Context, req ExchangeRequest) (ExchangeResponse, error) {
		if req.WaitAfter != nil {
			return ExchangeResponse{}, &RemoteError{Code: ErrorUnreachable}
		}
		return ExchangeResponse{Protocol: 2, HostID: peer.HostID, WaitState: &domain.DecisionWaitState{Epoch: "synthetic"}, Entries: []domain.DecisionEntry{entry}, Heads: domain.DecisionHeads{entry.Origin: {Seq: 2, ID: entry.ID}}}, nil
	}}
	s := NewScheduler(SchedulerDeps{Engine: NewEngine(EngineDeps{Ledger: local, HostID: "h_local"}), Links: waitStateLinks{peer}, Remote: func(StoredPeer) Remote { return remote }})
	w := &peerWorker{s: s, hostID: peer.HostID, waitState: &peerWaitState{peer: peer, capability: 2}, poke: make(chan struct{}, 1)}
	for attempt := range 3 {
		w.waitVerifiedLoop(ctx)
		select {
		case <-w.poke:
			if attempt != 0 {
				t.Fatal("unchanged duplicate requeued recovery after a wait error")
			}
		default:
			if attempt == 0 {
				t.Fatal("first verified duplicate omitted recovery")
			}
		}
	}
}
