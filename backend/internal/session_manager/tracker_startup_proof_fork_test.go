package sessionmanager

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

type trackerStartupFailureFixture struct {
	recovery    string
	missing     bool
	terminated  bool
	replacement bool
	failWrite   bool
	rowHandle   string
	rowLaunch   string
	controller  string
	chat        bool
}

type trackerStartupWriteFailureStore struct {
	*sqlite.Store
	fail bool
}

func (s *trackerStartupWriteFailureStore) FailTrackerIntakeSession(ctx context.Context, id domain.SessionID, at time.Time) error {
	if s.fail {
		s.fail = false
		return errors.New("startup failure write unavailable")
	}
	return s.Store.FailTrackerIntakeSession(ctx, id, at)
}

func verifyTrackerStartupFailure(t *testing.T, fixture trackerStartupFailureFixture) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	st := sqlitetest.MustOpenAt(t, dir)
	if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "mer", Config: testRoleAgents()}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(-time.Minute)
	metadata := domain.SessionMetadata{WorkspacePath: "/ws/original", Branch: "ao/original/root", RuntimeHandleID: "original-runtime", RuntimeLaunchID: "original-launch"}
	if fixture.replacement {
		metadata.RuntimeHandleID, metadata.RuntimeLaunchID, metadata.ControllerGeneration = "replacement-runtime", "replacement-launch", "replacement-controller"
	}
	if fixture.rowHandle != "" {
		metadata.RuntimeHandleID = fixture.rowHandle
	}
	if fixture.rowLaunch != "" {
		metadata.RuntimeLaunchID = fixture.rowLaunch
	}
	if fixture.controller != "" {
		metadata.ControllerGeneration = fixture.controller
	}
	if fixture.chat {
		metadata.RuntimeHandleID, metadata.RuntimeLaunchID = "", ""
	}
	seed := domain.SessionRecord{ProjectID: "mer", IssueID: "github:acme/mer#1", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, Metadata: metadata, Activity: domain.Activity{State: domain.ActivityIdle}, CreatedAt: now, UpdatedAt: now}
	if fixture.chat {
		seed.Mode = domain.SessionModeChat
	}
	limits := domain.AutomatedSessionLimits{MaxConcurrent: 3, MaxStartsPerPass: 2}
	rec, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
	if err != nil {
		t.Fatal(err)
	}
	if fixture.missing {
		if _, err := st.DeleteSession(ctx, rec.ID); err != nil {
			t.Fatal(err)
		}
	} else if fixture.terminated {
		rec.IsTerminated = true
		if err := st.UpdateSession(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	before, beforeFound, err := st.GetSession(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "ao.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, "UPDATE tracker_intake_handled SET recovery_state = ? WHERE session_id = ?", fixture.recovery, rec.ID); err != nil {
		t.Fatal(err)
	}
	rt, ws := &fakeRuntime{fencedResult: ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed}}, &fakeWorkspace{}
	wrapped := &trackerStartupWriteFailureStore{Store: st, fail: fixture.failWrite}
	m := New(Deps{Store: wrapped, Runtime: rt, Workspace: ws, Lifecycle: lifecycle.New(st, nil), BackgroundContext: ctx, DataDir: dir})
	if fixture.failWrite {
		if err := m.ReconcileStartupSafety(ctx); err == nil || !strings.Contains(err.Error(), "startup failure write unavailable") {
			t.Fatalf("startup error = %v, want write failure", err)
		}
		var state, raw string
		if err := db.QueryRowContext(ctx, "SELECT state, recovery_state FROM tracker_intake_handled WHERE session_id = ?", rec.ID).Scan(&state, &raw); err != nil {
			t.Fatal(err)
		}
		if state != "pending" || raw != fixture.recovery {
			t.Fatalf("failed write changed claim: %s %s", state, raw)
		}
	}
	if err := m.ReconcileStartupSafety(ctx); err != nil {
		t.Fatal(err)
	}
	var state, raw, recorded string
	if err := db.QueryRowContext(ctx, "SELECT state, recovery_state, recorded_at FROM tracker_intake_handled WHERE session_id = ?", rec.ID).Scan(&state, &raw, &recorded); err != nil {
		t.Fatal(err)
	}
	var original, actual map[string]any
	if err := json.Unmarshal([]byte(fixture.recovery), &original); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(raw), &actual); err != nil {
		t.Fatal(err)
	}
	var prior domain.TrackerIntakeRecoveryReservation
	if err := json.Unmarshal([]byte(fixture.recovery), &prior); err != nil {
		t.Fatal(err)
	}
	facts := domain.TrackerIntakeOwnership{ProjectID: rec.ProjectID, IssueID: rec.IssueID, SessionID: rec.ID, Recovery: prior}
	facts.Recovery.Failed = "interrupted"
	if beforeFound {
		facts.Session = &before
	}
	if prior.CapacityReleased && facts.HoldsCapacity() {
		original["capacityReleased"] = false
		original["stopProofPending"] = true
	}
	reason, _ := actual["failed"].(string)
	delete(actual, "failed")
	if state != "handled" || !strings.Contains(reason, "start") || !reflect.DeepEqual(original, actual) {
		t.Fatalf("startup claim = %s %s, want retained JSON plus failure", state, raw)
	}
	for range 2 {
		restarted := New(Deps{Store: st, Runtime: rt, Workspace: ws, Lifecycle: lifecycle.New(st, nil), BackgroundContext: ctx, DataDir: dir})
		if err := restarted.ReconcileStartupSafety(ctx); err != nil {
			t.Fatal(err)
		}
		var again, at string
		if err := db.QueryRowContext(ctx, "SELECT recovery_state, recorded_at FROM tracker_intake_handled WHERE session_id = ?", rec.ID).Scan(&again, &at); err != nil {
			t.Fatal(err)
		}
		if again != raw || at != recorded {
			t.Fatal("another startup rewrote a completed failure")
		}
	}
	after, found, err := st.GetSession(ctx, rec.ID)
	if err != nil || found != beforeFound || !reflect.DeepEqual(before, after) {
		t.Fatalf("startup changed session owner: before=%+v after=%+v found=%t err=%v", before, after, found, err)
	}
	if rt.created != 0 || rt.destroyed != 0 || ws.destroyed != 0 || ws.projectDestroyed != 0 {
		t.Fatalf("startup touched resources: runtime create=%d destroy=%d probes=%v workspace=%d project=%d", rt.created, rt.destroyed, rt.fencedRefs, ws.destroyed, ws.projectDestroyed)
	}
	allowed := map[string]int{}
	stoppedHint := prior.CapacityReleased || prior.ReleasedRuntimeLaunchID != "" || len(prior.ReleasedRuntimeHandleIDs) > 0 || prior.ReleasedControllerGeneration != "" || prior.RuntimeTeardownCompletedLaunchID != "" || len(prior.RuntimeTeardownCompletedHandleIDs) > 0 || before.RuntimeReleased()
	if stoppedHint {
		facts := domain.TrackerIntakeOwnership{ProjectID: rec.ProjectID, IssueID: rec.IssueID, SessionID: rec.ID, Recovery: prior}
		if beforeFound {
			facts.Session = &before
		}
		for _, owner := range facts.Owners() {
			if !owner.Unknown && owner.Controller == "" && !owner.Released {
				allowed[owner.HandleID+"/"+owner.LaunchID] = 3
			}
		}
	}
	for _, ref := range rt.fencedRefs {
		key := ref.Handle.ID + "/" + ref.Generation
		if ref.SessionID != rec.ID || allowed[key] == 0 {
			t.Fatalf("unexpected startup probe: %+v", ref)
		}
		allowed[key]--
	}
	for key, remaining := range allowed {
		if remaining != 0 {
			t.Errorf("missing eligible read-only probes for %s: %d", key, remaining)
		}
	}
	if _, err := st.CreateTrackerIntakeSession(ctx, seed, limits); !errors.Is(err, ports.ErrTrackerIntakeHandled) {
		t.Fatalf("automated retry error = %v, want handled guard", err)
	}
	if _, err := st.CreateSession(ctx, seed); err != nil {
		t.Fatalf("manual start rejected: %v", err)
	}
}

type trackerStartupLookupBarrierStore struct {
	Store
	id      domain.SessionID
	calls   atomic.Int32
	started chan struct{}
	release chan struct{}
}

func (s *trackerStartupLookupBarrierStore) GetPendingTrackerIntakeRecovery(ctx context.Context, id domain.SessionID) (domain.TrackerIntakeRecoveryReservation, bool, error) {
	if id == s.id && s.calls.Add(1) == 2 {
		close(s.started)
		select {
		case <-s.release:
		case <-ctx.Done():
			return domain.TrackerIntakeRecoveryReservation{}, false, ctx.Err()
		}
	}
	return s.Store.GetPendingTrackerIntakeRecovery(ctx, id)
}

func TestTrackerStartupExactOwnerSurvivesRepeatedRestart(t *testing.T) {
	for _, proof := range []ports.FencedProbeResult{
		{Liveness: ports.FencedAlive, Reason: ports.FencedReasonExactMatch},
		{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed},
	} {
		t.Run(fmt.Sprint(proof.Liveness), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			st := sqlitetest.MustOpen(t)
			if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "mer", Config: testRoleAgents()}); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC().Add(-time.Minute)
			rec, err := st.CreateTrackerIntakeSession(ctx, domain.SessionRecord{
				ProjectID: "mer", IssueID: "github:acme/mer#repeat", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI,
				Activity: domain.Activity{State: domain.ActivityIdle}, CreatedAt: now, UpdatedAt: now,
				Metadata: domain.SessionMetadata{WorkspacePath: "/ws/repeat", Branch: "b", RuntimeHandleID: "repeat-runtime", RuntimeLaunchID: "repeat-launch"},
			}, domain.AutomatedSessionLimits{MaxConcurrent: 3, MaxStartsPerPass: 2})
			if err != nil {
				t.Fatal(err)
			}
			if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, domain.TrackerIntakeRecoveryReservation{RuntimeLaunchID: "repeat-launch", RuntimeHandleIDs: []string{"repeat-runtime"}, DeliveryPossible: true}); err != nil {
				t.Fatal(err)
			}
			rt, ws := &fakeRuntime{fencedResult: proof}, &fakeWorkspace{}
			for restart := range 2 {
				lcm := lifecycle.New(st, nil)
				m := New(Deps{Store: st, Runtime: rt, Workspace: ws, Lifecycle: lcm, BackgroundContext: ctx})
				m.startupHealthRetryDelays = nil
				lcm.SetSessionOperationGate(m)
				if err := m.Reconcile(ctx); err != nil {
					t.Fatal(err)
				}
				current, found, err := st.GetSession(ctx, rec.ID)
				if err != nil || !found {
					t.Fatalf("read owner: found=%t err=%v", found, err)
				}
				if current.IsTerminated || current.Activity.State != domain.ActivityIdle || current.RuntimeReleased() || !m.SessionOwnershipObservationInProgress(rec.ID) || m.SessionMutationInProgress(rec.ID) {
					t.Fatalf("restart %d lost exact-owner safety: session=%+v observation=%t mutation=%t", restart+1, current, m.SessionOwnershipObservationInProgress(rec.ID), m.SessionMutationInProgress(rec.ID))
				}
				pending, err := st.ListPendingTrackerIntakeClaims(ctx)
				if err != nil || len(pending) != 0 {
					t.Fatalf("restart %d pending=%+v err=%v", restart+1, pending, err)
				}
				handled, err := st.ListTrackerIntakeHandled(ctx, "mer")
				if err != nil || len(handled) != 1 || handled[0].SessionID != rec.ID {
					t.Fatalf("restart %d handled=%+v err=%v", restart+1, handled, err)
				}
			}
			if rt.created != 0 || rt.destroyed != 0 || ws.destroyed != 0 {
				t.Fatal("restart launched or destroyed a resource")
			}
		})
	}
}

func TestTrackerStartupKeepsLedgerSessionIDsReserved(t *testing.T) {
	for _, kind := range []string{"empty", "missing", "pending missing"} {
		for _, manualFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/manual_first_%t", kind, manualFirst), func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				st := sqlitetest.MustOpen(t)
				if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "mer", Config: testRoleAgents()}); err != nil {
					t.Fatal(err)
				}
				now := time.Now().UTC()
				limits := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
				seed := domain.SessionRecord{ProjectID: "mer", IssueID: "github:example/repo#old", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, Activity: domain.Activity{State: domain.ActivityIdle}, CreatedAt: now, UpdatedAt: now}
				original, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
				if err != nil {
					t.Fatal(err)
				}
				if kind != "empty" {
					if deleted, err := st.DeleteSession(ctx, original.ID); err != nil || !deleted {
						t.Fatalf("delete seed: %t %v", deleted, err)
					}
				}
				var managerStore Store = st
				if kind == "pending missing" {
					managerStore = &failingPendingClaimListStore{Store: st}
					limits.MaxConcurrent++
				}
				lcm := lifecycle.New(st, nil)
				m := New(Deps{Store: managerStore, Runtime: &fakeRuntime{}, Workspace: &fakeWorkspace{}, Lifecycle: lcm, BackgroundContext: ctx, DataDir: t.TempDir()})
				m.startupHealthRetryDelays = nil
				lcm.SetSessionOperationGate(m)
				if err := m.Reconcile(ctx); err != nil {
					t.Fatal(err)
				}
				wait, cancelWait := context.WithTimeout(ctx, 5*time.Second)
				defer cancelWait()
				if err := m.WaitBackgroundWorkers(wait); err != nil {
					t.Fatal(err)
				}
				if _, found, err := st.GetSession(ctx, original.ID); err != nil || found {
					t.Fatalf("original seed remains: found=%t err=%v", found, err)
				}
				if kind == "pending missing" {
					if err := m.PrepareTrackerIntake(ctx); err == nil {
						t.Fatal("automatic intake gate opened on failed list read")
					}
					if _, pending, err := st.GetPendingTrackerIntakeRecovery(ctx, original.ID); err != nil || !pending {
						t.Fatalf("pending reservation lost: %t %v", pending, err)
					}
				} else if _, failed, err := st.GetFailedTrackerIntakeRecovery(ctx, original.ID); err != nil || !failed {
					t.Fatalf("handled failure lost: %t %v", failed, err)
				}
				seen := map[domain.SessionID]bool{original.ID: true}
				if manualFirst {
					manual, err := st.CreateSession(ctx, seed)
					if err != nil {
						t.Fatal(err)
					}
					if seen[manual.ID] {
						t.Fatalf("manual start aliases ledger identity %s", manual.ID)
					}
					seen[manual.ID] = true
					limits.MaxConcurrent++
				}
				for _, issue := range []domain.IssueID{"github:example/repo#new1", "github:example/repo#new2"} {
					seed.IssueID = issue
					next, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
					if err != nil {
						t.Fatalf("fresh ticket %s: %v", issue, err)
					}
					if seen[next.ID] {
						t.Fatalf("fresh ticket aliases reserved identity %s", next.ID)
					}
					seen[next.ID] = true
					if err := st.CommitTrackerIntakeSession(ctx, next.ID, now); err != nil {
						t.Fatal(err)
					}
					next.IsTerminated = true
					if err := st.UpdateSession(ctx, next); err != nil {
						t.Fatal(err)
					}
				}
				seed.IssueID = original.IssueID
				_, err = st.CreateTrackerIntakeSession(ctx, seed, limits)
				want := ports.ErrTrackerIntakeHandled
				if kind == "pending missing" {
					want = ports.ErrTrackerIntakeActive
				}
				if !errors.Is(err, want) {
					t.Fatalf("original duplicate guard=%v, want%v", err, want)
				}
				if _, found, err := st.GetSession(ctx, original.ID); err != nil || found {
					t.Fatalf("ledger identity became a new session: %t %v", found, err)
				}
				if kind != "pending missing" {
					handled, err := st.ListTrackerIntakeHandled(ctx, "mer")
					if err != nil {
						t.Fatal(err)
					}
					matched := false
					for _, claim := range handled {
						if claim.IssueID == original.IssueID {
							matched = claim.SessionID == original.ID
						}
					}
					if !matched {
						t.Fatal("original handled identity changed")
					}
				}
			})
		}
	}
}

func TestTrackerStartupStoppedResumableOwnerFreesCapacity(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := sqlitetest.MustOpen(t)
	if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "mer", Config: testRoleAgents()}); err != nil {
		t.Fatal(err)
	}
	limits := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
	now := time.Now().UTC()
	seed := domain.SessionRecord{ProjectID: "mer", IssueID: "github:acme/mer#stopped", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, Activity: domain.Activity{State: domain.ActivityIdle}, CreatedAt: now, UpdatedAt: now, Metadata: domain.SessionMetadata{WorkspacePath: "/ws/stopped", Branch: "ao/stopped/root", RuntimeHandleID: "stopped-runtime", RuntimeLaunchID: "stopped-launch"}}
	rec, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, domain.TrackerIntakeRecoveryReservation{RuntimeHandleIDs: []string{"stopped-runtime"}, RuntimeLaunchID: "stopped-launch"}); err != nil {
		t.Fatal(err)
	}
	rt, ws := &fakeRuntime{}, &fakeWorkspace{}
	lcm := lifecycle.New(st, nil)
	m := New(Deps{Store: st, Runtime: rt, Workspace: ws, Lifecycle: lcm, BackgroundContext: ctx})
	lcm.SetSessionOperationGate(m)
	if err := m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	stopped, found, err := st.GetSession(ctx, rec.ID)
	if err != nil || !found || stopped.IsTerminated || stopped.Activity.State != domain.ActivityExited || !stopped.RuntimeReleased() {
		t.Fatalf("owner not stopped and resumable: %+v found=%t err=%v", stopped, found, err)
	}
	seed.IssueID = "github:acme/mer#next"
	seed.Metadata = domain.SessionMetadata{}
	next, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
	if err != nil {
		t.Fatalf("stopped resumable owner consumes capacity: %v", err)
	}
	seed.IssueID = "github:acme/mer#third"
	if _, err := st.CreateTrackerIntakeSession(ctx, seed, limits); !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
		t.Fatalf("active replacement capacity error=%v", err)
	}
	next.IsTerminated = true
	if err := st.UpdateSession(ctx, next); err != nil {
		t.Fatal(err)
	}
	if err := st.ReconcileTrackerIntakeSession(ctx, next.ID, now); err != nil {
		t.Fatal(err)
	}
	stopped.Activity.State = domain.ActivityIdle
	stopped.Metadata.RuntimeLaunchID = "restored-launch"
	if err := st.UpdateSession(ctx, stopped); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateTrackerIntakeSession(ctx, seed, limits); !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
		t.Fatalf("restored owner capacity error=%v", err)
	}
	if rt.created != 0 || rt.destroyed != 0 || ws.destroyed != 0 {
		t.Fatal("startup launched or destroyed resources")
	}
}
