package sessioncontract

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

type forkSweepStore struct {
	*fakeStore
	beforeGet func(context.Context, domain.SessionID) error
	reads     atomic.Int64
}

func (s *forkSweepStore) GetSession(ctx context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	s.reads.Add(1)
	if s.beforeGet != nil {
		if err := s.beforeGet(ctx, id); err != nil {
			return domain.SessionRecord{}, false, err
		}
	}
	return s.fakeStore.GetSession(ctx, id)
}

func TestSweepSkipsListedSessionsWithoutContract(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	base, id := contractFixture(now)
	worker := base.sessions[id]
	for i := range 500 {
		ended := worker
		ended.ID = domain.SessionID(fmt.Sprintf("ended-%d", i))
		ended.IsTerminated = true
		ended.Activity.State = domain.ActivityExited
		switch i % 3 {
		case 0:
			ended.Goal = ""
		case 1:
			ended.TimeboxDeadlineAt = nil
		case 2:
			ended.Goal = ""
			ended.TimeboxDeadlineAt = nil
		}
		base.sessions[ended.ID] = ended
		base.list = append(base.list, ended)
	}
	base.list = append(base.list, worker)
	store := &forkSweepStore{fakeStore: base}
	nudger := &fakeNudger{sent: true}
	c := New(store, nudger, nil, nil, Config{Clock: func() time.Time { return now }})
	if err := c.Sweep(context.Background()); err != nil {
		t.Fatal(err)
	}
	reads := store.reads.Load()
	t.Logf("individual session reads: %d (500 ended without contract + one contracted worker)", reads)
	if reads != 1 {
		t.Errorf("individual reads = %d, want 1", reads)
	}
	if len(nudger.callLog()) != 1 || base.sessions[id].ContractStallNudgedAt == nil {
		t.Fatalf("contracted worker was not nudged: calls=%v", nudger.callLog())
	}
}

func TestSweepKeepsFreshCandidateState(t *testing.T) {
	for _, tc := range []struct {
		name      string
		listed    func(*domain.SessionRecord)
		fresh     func(*domain.SessionRecord)
		wantNudge bool
	}{
		{name: "restored worker", listed: func(r *domain.SessionRecord) { r.IsTerminated = true }, wantNudge: true},
		{name: "resumed worker", listed: func(r *domain.SessionRecord) { r.Activity.State = domain.ActivityExited }, wantNudge: true},
		{name: "worker kind changed", listed: func(r *domain.SessionRecord) { r.Kind = domain.KindOrchestrator }, wantNudge: true},
		{name: "contract reopened", listed: func(r *domain.SessionRecord) { r.ContractOutcome = domain.SessionContractOutcomeMet }, wantNudge: true},
		{name: "terminated after list", fresh: func(r *domain.SessionRecord) { r.IsTerminated = true }},
		{name: "finished after list", fresh: func(r *domain.SessionRecord) { r.ContractOutcome = domain.SessionContractOutcomeMet }},
		{name: "active after list", fresh: func(r *domain.SessionRecord) { r.Activity.State = domain.ActivityActive }},
		{name: "goal removed after list", fresh: func(r *domain.SessionRecord) { r.Goal = "" }},
		{name: "deadline removed after list", fresh: func(r *domain.SessionRecord) { r.TimeboxDeadlineAt = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
			base, id := contractFixture(now)
			listed, fresh := base.sessions[id], base.sessions[id]
			if tc.listed != nil {
				tc.listed(&listed)
			}
			if tc.fresh != nil {
				tc.fresh(&fresh)
			}
			base.list = []domain.SessionRecord{listed}
			reading, release, updated := make(chan struct{}), make(chan struct{}), make(chan struct{})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			store := &forkSweepStore{fakeStore: base, beforeGet: func(ctx context.Context, _ domain.SessionID) error {
				close(reading)
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}}
			go func() {
				defer close(updated)
				select {
				case <-reading:
					base.sessions[id] = fresh
				case <-ctx.Done():
				}
				close(release)
			}()
			nudger := &fakeNudger{sent: true}
			c := New(store, nudger, nil, nil, Config{Clock: func() time.Time { return now }})
			if err := c.Sweep(ctx); err != nil {
				t.Fatal(err)
			}
			<-updated
			if reads := store.reads.Load(); reads != 1 {
				t.Fatalf("individual reads = %d, want 1", reads)
			}
			if got := base.sessions[id].ContractStallNudgedAt != nil; got != tc.wantNudge {
				t.Fatalf("nudged = %v, want %v; calls=%v", got, tc.wantNudge, nudger.callLog())
			}
		})
	}
}

func TestSweepIsolatesCandidateReadError(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	base, id := contractFixture(now)
	broken := base.sessions[id]
	broken.ID = "unreadable-worker"
	base.list = []domain.SessionRecord{broken, base.sessions[id]}
	store := &forkSweepStore{fakeStore: base, beforeGet: func(_ context.Context, readID domain.SessionID) error {
		if readID == broken.ID {
			return errors.New("synthetic session read failure")
		}
		return nil
	}}
	nudger := &fakeNudger{sent: true}
	c := New(store, nudger, nil, nil, Config{Clock: func() time.Time { return now }})
	if err := c.Sweep(context.Background()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if reads := store.reads.Load(); reads != 2 {
		t.Fatalf("individual reads = %d, want 2 candidates", reads)
	}
	if base.sessions[id].ContractStallNudgedAt == nil || len(nudger.callLog()) != 1 {
		t.Fatalf("healthy worker was not nudged after read failure: calls=%v", nudger.callLog())
	}
}
