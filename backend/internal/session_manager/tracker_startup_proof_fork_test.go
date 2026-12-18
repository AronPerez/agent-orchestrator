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
	rt, ws := &fakeRuntime{}, &fakeWorkspace{}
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
	if rt.created != 0 || rt.destroyed != 0 || ws.destroyed != 0 || ws.projectDestroyed != 0 || len(rt.fencedRefs) != 0 {
		t.Fatalf("startup touched resources: runtime create=%d destroy=%d probes=%v workspace=%d project=%d", rt.created, rt.destroyed, rt.fencedRefs, ws.destroyed, ws.projectDestroyed)
	}
	if _, err := st.CreateTrackerIntakeSession(ctx, seed, limits); !errors.Is(err, ports.ErrTrackerIntakeHandled) {
		t.Fatalf("automated retry error = %v, want handled guard", err)
	}
	if _, err := st.CreateSession(ctx, seed); err != nil {
		t.Fatalf("manual start rejected: %v", err)
	}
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

func TestTrackerStartupReapPreservesTerminatedReplacement(t *testing.T) {
	for _, sharedHandle := range []bool{false, true} {
		t.Run(fmt.Sprint(sharedHandle), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			st := sqlitetest.MustOpen(t)
			if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "mer", Config: testRoleAgents()}); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			rec, err := st.CreateTrackerIntakeSession(ctx, domain.SessionRecord{ProjectID: "mer", IssueID: "github:acme/mer#replacement", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, IsTerminated: true, Activity: domain.Activity{State: domain.ActivityExited}, CreatedAt: now, UpdatedAt: now, Metadata: domain.SessionMetadata{WorkspacePath: "/ws/kept", RuntimeHandleID: "prior-runtime", RuntimeLaunchID: "prior-launch"}}, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1})
			if err != nil {
				t.Fatal(err)
			}
			replacement := "replacement-runtime"
			if sharedHandle {
				replacement = "prior-runtime"
			}
			if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, domain.TrackerIntakeRecoveryReservation{WorkspacePath: "/ws/kept", RuntimeHandleIDs: []string{replacement}, RuntimeLaunchID: "replacement-launch", DeliveryPossible: true}); err != nil {
				t.Fatal(err)
			}
			before, found, err := st.GetSession(ctx, rec.ID)
			if err != nil || !found {
				t.Fatal(err)
			}

			rt := &fakeRuntime{aliveByHandle: map[string]bool{"prior-runtime": true, replacement: true}, fencedResult: ports.FencedProbeResult{Liveness: ports.FencedAlive, Reason: ports.FencedReasonExactMatch}}
			ws := &fakeWorkspace{}
			lcm := lifecycle.New(st, nil)
			m := New(Deps{Store: st, Runtime: rt, Workspace: ws, Lifecycle: lcm, BackgroundContext: ctx})
			lcm.SetSessionOperationGate(m)
			if err := m.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			if rt.destroyed != 0 || ws.destroyed != 0 || !rt.aliveByHandle[replacement] {
				t.Fatalf("startup reaped live replacement: runtimeDestroy=%d workspaceDestroy=%d replacementAlive=%t", rt.destroyed, ws.destroyed, rt.aliveByHandle[replacement])
			}
			current, found, err := st.GetSession(ctx, rec.ID)
			if err != nil || !found || !reflect.DeepEqual(before, current) {
				t.Fatalf("terminated owner changed: found=%t err=%v current=%+v", found, err, current)
			}
			if _, pending, err := st.GetPendingTrackerIntakeRecovery(ctx, rec.ID); err != nil || pending {
				t.Fatalf("startup claim pending=%t err=%v", pending, err)
			}
			if rt.created != 0 {
				t.Fatal("startup replayed ticket")
			}
		})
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

func TestTrackerStartupReapsFailedOwnerWithoutReplacement(t *testing.T) {
	for _, tt := range []struct {
		name             string
		reserved         string
		launch           string
		probe            ports.FencedProbeResult
		replacementAlive bool
		wantDestroy      int
	}{
		{name: "workspace only", wantDestroy: 1},
		{name: "absent replacement", reserved: "other-runtime", launch: "other-launch", probe: ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}, wantDestroy: 1},
		{name: "unknown replacement", reserved: "other-runtime", launch: "other-launch", probe: ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed}},
		{name: "live replacement", reserved: "other-runtime", launch: "other-launch", probe: ports.FencedProbeResult{Liveness: ports.FencedAlive, Reason: ports.FencedReasonExactMatch}, replacementAlive: true},
		{name: "shared handle", reserved: "prior-runtime", launch: "other-launch", probe: ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonGenerationMismatch}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			st := sqlitetest.MustOpen(t)
			if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "mer", Config: testRoleAgents()}); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			rec, err := st.CreateTrackerIntakeSession(ctx, domain.SessionRecord{ProjectID: "mer", IssueID: "github:acme/mer#leaked", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, Activity: domain.Activity{State: domain.ActivityExited}, IsTerminated: true, CreatedAt: now, UpdatedAt: now, Metadata: domain.SessionMetadata{WorkspacePath: "/ws/leaked", Branch: "ao/leaked/root", RuntimeHandleID: "prior-runtime", RuntimeLaunchID: "prior-launch"}}, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1})
			if err != nil {
				t.Fatal(err)
			}
			owner := domain.TrackerIntakeRecoveryReservation{WorkspacePath: "/ws/leaked"}
			if tt.reserved != "" {
				owner.RuntimeHandleIDs = []string{tt.reserved}
				owner.RuntimeLaunchID = tt.launch
			}
			if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, owner); err != nil {
				t.Fatal(err)
			}
			before, found, err := st.GetSession(ctx, rec.ID)
			if err != nil || !found {
				t.Fatal(err)
			}
			rt := &fakeRuntime{aliveByHandle: map[string]bool{"prior-runtime": true}, fencedResult: tt.probe}
			if tt.reserved != "prior-runtime" && tt.reserved != "" {
				rt.aliveByHandle[tt.reserved] = tt.replacementAlive
			}
			ws := &fakeWorkspace{}
			lcm := lifecycle.New(st, nil)
			m := New(Deps{Store: st, Runtime: rt, Workspace: ws, Lifecycle: lcm, BackgroundContext: ctx})
			lcm.SetSessionOperationGate(m)
			if err := m.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			if rt.destroyed != tt.wantDestroy {
				t.Fatalf("runtime destroy=%d, want%d", rt.destroyed, tt.wantDestroy)
			}
			if err := m.reconcileReap(ctx, before); err != nil {
				t.Fatal(err)
			}
			if rt.destroyed != tt.wantDestroy {
				t.Fatalf("repeated reap destroy=%d, want%d", rt.destroyed, tt.wantDestroy)
			}
			current, found, err := st.GetSession(ctx, rec.ID)
			if err != nil || !found || !reflect.DeepEqual(before, current) {
				t.Fatalf("reap changed stored owner: found=%t err=%v current=%+v", found, err, current)
			}
			if rt.created != 0 || ws.destroyed != 0 || ws.projectDestroyed != 0 {
				t.Fatal("reap replayed a task or touched the workspace")
			}
			if tt.wantDestroy == 0 && !rt.aliveByHandle["prior-runtime"] {
				t.Fatal("uncertain or replacement owner was destroyed")
			}
		})
	}
}

func TestTrackerStartupPreservesUnpublishedResources(t *testing.T) {
	for _, tt := range []struct {
		name     string
		mode     domain.SessionMode
		owner    domain.TrackerIntakeRecoveryReservation
		preserve bool
	}{
		{name: "terminal", mode: domain.SessionModeTUI, preserve: true, owner: domain.TrackerIntakeRecoveryReservation{WorkspacePath: "/ws/unpublished", Branch: "ao/unpublished/root", RuntimeLaunchID: "reserved-launch", RuntimeHandleIDs: []string{"reserved-runtime"}, DeliveryPossible: true}},
		{name: "chat", mode: domain.SessionModeChat, preserve: true, owner: domain.TrackerIntakeRecoveryReservation{WorkspacePath: "/ws/unpublished", Branch: "ao/unpublished/root", ControllerPossible: true, ControllerGeneration: "reserved-controller", DeliveryPossible: true}},
		{name: "workspace", mode: domain.SessionModeTUI, preserve: true, owner: domain.TrackerIntakeRecoveryReservation{WorkspacePath: "/ws/unpublished", Branch: "ao/unpublished/root", WorkspaceCreationIntent: true}},
		{name: "empty seed", mode: domain.SessionModeTUI},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			st := sqlitetest.MustOpen(t)
			if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "mer", Config: testRoleAgents()}); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			limits := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
			seed := domain.SessionRecord{ProjectID: "mer", IssueID: "github:example/repo#seed", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: tt.mode, Activity: domain.Activity{State: domain.ActivityIdle}, CreatedAt: now, UpdatedAt: now}
			rec, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, tt.owner); err != nil {
				t.Fatal(err)
			}
			before, found, err := st.GetSession(ctx, rec.ID)
			if err != nil || !found {
				t.Fatal(err)
			}
			prior, pending, err := st.GetPendingTrackerIntakeRecovery(ctx, rec.ID)
			if err != nil || !pending {
				t.Fatal(err)
			}
			rt := &fakeRuntime{aliveByHandle: map[string]bool{"reserved-runtime": true}}
			ws := &fakeWorkspace{}
			chat := &failingStopChatLauncher{recordingLauncher: &recordingLauncher{}, err: errors.New("reserved controller stop is unconfirmed")}
			for restart := range 2 {
				lcm := lifecycle.New(st, nil)
				m := New(Deps{Store: st, Runtime: rt, Workspace: ws, Lifecycle: lcm, BackgroundContext: ctx, DataDir: t.TempDir()})
				m.chat = chat
				m.startupHealthRetryDelays = nil
				lcm.SetSessionOperationGate(m)
				if err := m.Reconcile(ctx); err != nil {
					t.Fatal(err)
				}
				current, ok, err := st.GetSession(ctx, rec.ID)
				if err != nil {
					t.Fatal(err)
				}
				if tt.preserve {
					if !ok || !reflect.DeepEqual(before, current) {
						t.Fatalf("restart%d lost unpublished resource owner: found=%t terminated=%t", restart+1, ok, current.IsTerminated)
					}
					if !m.SessionOwnershipObservationInProgress(rec.ID) || m.SessionMutationInProgress(rec.ID) {
						t.Fatal("unpublished owner needs an observation-only fence")
					}
				} else if ok {
					t.Fatalf("empty seed was not rolled back: %+v", current)
				}
				owner, failed, err := st.GetFailedTrackerIntakeRecovery(ctx, rec.ID)
				if err != nil || !failed || owner.Failed == "" {
					t.Fatalf("handled failure missing: %+v failed=%t err=%v", owner, failed, err)
				}
				owner.Failed = ""
				want, _ := json.Marshal(prior)
				got, _ := json.Marshal(owner)
				if string(want) != string(got) {
					t.Fatalf("reservation changed: prior=%s current=%s", want, got)
				}
				if _, pending, err := st.GetPendingTrackerIntakeRecovery(ctx, rec.ID); err != nil || pending {
					t.Fatalf("claim not handled: pending=%t err=%v", pending, err)
				}
			}
			if rt.created != 0 || rt.destroyed != 0 || ws.createCount != 0 || ws.destroyed != 0 || ws.projectDestroyed != 0 || len(chat.stopped) != 0 || len(chat.started) != 0 || len(chat.turns) != 0 {
				t.Fatal("startup replayed, adopted or destroyed reserved resources")
			}
			if _, err := st.CreateTrackerIntakeSession(ctx, seed, limits); !errors.Is(err, ports.ErrTrackerIntakeHandled) {
				t.Fatalf("duplicate guard=%v", err)
			}
			if tt.preserve {
				seed.IssueID = "github:example/repo#next"
				_, err = st.CreateTrackerIntakeSession(ctx, seed, limits)
				if !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
					t.Fatalf("unpublished owner stopped consuming capacity: %v", err)
				}
			} else if rows, err := st.ListAllSessions(ctx); err != nil || len(rows) != 0 {
				t.Fatalf("empty seed rollback left sessions=%d err=%v", len(rows), err)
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

func TestKillFailedTrackerIntakeChecksOwnerBeforeSideEffects(t *testing.T) {
	for _, kind := range []string{"unpublished terminal", "unpublished workspace", "unpublished Chat", "replacement terminal", "replacement Chat", "unreadable owner", "matching terminal", "matching Chat", "released reservation", "pending owner"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			dir := t.TempDir()
			st := sqlitetest.MustOpenAt(t, dir)
			if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "mer", Config: testRoleAgents()}); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			seed := domain.SessionRecord{ProjectID: "mer", IssueID: "github:example/repo#kill", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, Activity: domain.Activity{State: domain.ActivityIdle}, CreatedAt: now, UpdatedAt: now}
			owner := domain.TrackerIntakeRecoveryReservation{WorkspacePath: "/ws/reserved", Branch: "reserved", RuntimeLaunchID: "reserved-launch", RuntimeHandleIDs: []string{"reserved-runtime"}, DeliveryPossible: true}
			blocked := true
			switch kind {
			case "unpublished workspace":
				owner = domain.TrackerIntakeRecoveryReservation{WorkspacePath: "/ws/reserved", WorkspaceCreationIntent: true}
			case "unpublished Chat", "replacement Chat", "matching Chat":
				seed.Mode = domain.SessionModeChat
				owner = domain.TrackerIntakeRecoveryReservation{ControllerPossible: true, ControllerGeneration: "reserved-controller", DeliveryPossible: true}
				if kind != "unpublished Chat" {
					seed.Metadata.ControllerGeneration = "old-controller"
				}
				if kind == "matching Chat" {
					seed.Metadata.ControllerGeneration = owner.ControllerGeneration
					blocked = false
				}
			case "replacement terminal":
				seed.Metadata = domain.SessionMetadata{WorkspacePath: owner.WorkspacePath, Branch: owner.Branch, RuntimeHandleID: "old-runtime", RuntimeLaunchID: "old-launch"}
			case "matching terminal", "released reservation":
				seed.Metadata = domain.SessionMetadata{WorkspacePath: owner.WorkspacePath, Branch: owner.Branch, RuntimeHandleID: "reserved-runtime", RuntimeLaunchID: owner.RuntimeLaunchID}
				blocked = false
				if kind == "released reservation" {
					owner.CapacityReleased = true
					owner.ReleasedRuntimeLaunchID = owner.RuntimeLaunchID
					owner.ReleasedRuntimeHandleIDs = owner.RuntimeHandleIDs
					seed.Metadata.RuntimeHandleID, seed.Metadata.RuntimeLaunchID = "new-runtime", "new-launch"
				}
			case "pending owner":
				blocked = false
			}
			rec, err := st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1})
			if err != nil {
				t.Fatal(err)
			}
			if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, owner); err != nil {
				t.Fatal(err)
			}
			if kind != "pending owner" {
				if err := st.FailTrackerIntakeSession(ctx, rec.ID, now); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "unreadable owner" {
				db, err := sql.Open("sqlite", filepath.Join(dir, "ao.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state = '{"failed":"start failed","runtimeHandleIds":42}' WHERE session_id = ?`, rec.ID); err != nil {
					t.Fatal(err)
				}
			}
			child, err := st.CreateSession(ctx, domain.SessionRecord{ProjectID: "mer", Kind: domain.KindSubagent, ParentSessionID: rec.ID, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, Activity: domain.Activity{State: domain.ActivityIdle}, CreatedAt: now, UpdatedAt: now, Metadata: domain.SessionMetadata{RuntimeHandleID: "child-runtime", RuntimeLaunchID: "child-launch"}})
			if err != nil {
				t.Fatal(err)
			}
			before, _, err := st.GetSession(ctx, rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			rt := &fakeRuntime{fencedResult: ports.FencedProbeResult{Liveness: ports.FencedAlive, Reason: ports.FencedReasonExactMatch}}
			ws := &fakeWorkspace{}
			chat := &failingStopChatLauncher{recordingLauncher: &recordingLauncher{}}
			lcm := lifecycle.New(st, nil)
			m := New(Deps{Store: st, Runtime: rt, Agents: fakeAgents{}, Workspace: ws, Lifecycle: lcm, BackgroundContext: ctx, DataDir: dir})
			m.chat = chat
			lcm.SetSessionOperationGate(m)
			_, killErr := m.Kill(ctx, rec.ID)
			after, found, err := st.GetSession(ctx, rec.ID)
			if err != nil || !found {
				t.Fatalf("owner read: found=%t err=%v", found, err)
			}
			childAfter, found, err := st.GetSession(ctx, child.ID)
			if err != nil || !found {
				t.Fatalf("child read: found=%t err=%v", found, err)
			}
			if blocked {
				if killErr == nil || !reflect.DeepEqual(before, after) || childAfter.IsTerminated || rt.destroyed != 0 || ws.destroyed != 0 || ws.projectDestroyed != 0 || len(chat.stopped) != 0 {
					t.Fatalf("ambiguous Kill had effects: err=%v ownerChanged=%t childTerminated=%t runtimes=%d workspaces=%d controllers=%v", killErr, !reflect.DeepEqual(before, after), childAfter.IsTerminated, rt.destroyed, ws.destroyed, chat.stopped)
				}
			} else if killErr != nil || !after.IsTerminated || !childAfter.IsTerminated {
				t.Fatalf("safe Kill refused: err=%v ownerTerminated=%t childTerminated=%t", killErr, after.IsTerminated, childAfter.IsTerminated)
			}
		})
	}
}
