package trackerintake

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestStartupFailsPendingClaimsBeforeWatcherWithoutReplay(t *testing.T) {
	for _, withSession := range []bool{false, true} {
		t.Run(fmt.Sprint(withSession), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			dir := t.TempDir()
			store := sqlitetest.MustOpenAt(t, dir)
			project := domain.ProjectRecord{ID: "demo", RepoOriginURL: "https://github.com/acme/demo.git", Config: domain.ProjectConfig{TrackerIntake: domain.TrackerIntakeConfig{Enabled: true, Assignee: "alice"}}}
			if err := store.UpsertProject(ctx, project); err != nil {
				t.Fatal(err)
			}
			limits := domain.AutomatedSessionLimits{MaxConcurrent: 3, MaxStartsPerPass: 2}
			seed := domain.SessionRecord{ProjectID: "demo", Kind: domain.KindWorker, Harness: domain.HarnessFake, IssueID: "github:acme/demo#1", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
			rec, err := store.CreateTrackerIntakeSession(ctx, seed, limits)
			if err != nil {
				t.Fatal(err)
			}
			if !withSession {
				if _, err := store.DeleteSession(ctx, rec.ID); err != nil {
					t.Fatal(err)
				}
			}
			db, err := sql.Open("sqlite", filepath.Join(dir, "ao.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			original := `{"workspacePath":"/old/worktree","runtimeHandleIds":["old-runtime"],"deliveryPossible":true,"unknownLegacyKey":{"keep":true}}`
			if _, err := db.ExecContext(ctx, "UPDATE tracker_intake_handled SET recovery_state = ? WHERE session_id = ?", original, rec.ID); err != nil {
				t.Fatal(err)
			}
			manager := sessionmanager.New(sessionmanager.Deps{Store: store, BackgroundContext: ctx})
			if err := manager.ReconcileStartupSafety(ctx); err != nil {
				t.Fatal(err)
			}
			var state, raw string
			if err := db.QueryRowContext(ctx, "SELECT state, recovery_state FROM tracker_intake_handled WHERE session_id = ?", rec.ID).Scan(&state, &raw); err != nil {
				t.Fatal(err)
			}
			var before, after map[string]any
			if err := json.Unmarshal([]byte(original), &before); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(raw), &after); err != nil {
				t.Fatal(err)
			}
			reason, _ := after["failed"].(string)
			if state != "handled" || !strings.Contains(reason, "start") {
				t.Fatalf("claim = %s %s, want handled failure with readable reason", state, raw)
			}
			delete(after, "failed")
			encodedBefore, _ := json.Marshal(before)
			encodedAfter, _ := json.Marshal(after)
			if string(encodedBefore) != string(encodedAfter) {
				t.Fatalf("recovery keys changed: before=%s after=%s", encodedBefore, encodedAfter)
			}
			tracker := &fakeTracker{issues: []domain.Issue{{ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: "acme/demo#1"}, State: domain.IssueOpen, Assignees: []string{"alice"}}}}
			spawner := &fakeSpawner{}
			watcher := New(singleResolver(tracker), store, spawner, Config{Logger: discardLogger()})
			for pass := 0; pass < 2; pass++ {
				if err := watcher.Poll(ctx); err != nil {
					t.Fatal(err)
				}
			}
			manager = sessionmanager.New(sessionmanager.Deps{Store: store, BackgroundContext: ctx})
			if err := manager.ReconcileStartupSafety(ctx); err != nil {
				t.Fatal(err)
			}
			if err := watcher.Poll(ctx); err != nil {
				t.Fatal(err)
			}
			if len(spawner.calls) != 0 {
				t.Fatalf("watcher replayed failed claim: %+v", spawner.calls)
			}
			if _, err := store.CreateTrackerIntakeSession(ctx, seed, limits); !errors.Is(err, ports.ErrTrackerIntakeHandled) {
				t.Fatalf("automated retry = %v, want ErrTrackerIntakeHandled", err)
			}
			if _, err := store.CreateSession(ctx, seed); err != nil {
				t.Fatalf("manual start blocked: %v", err)
			}
			var again string
			if err := db.QueryRowContext(ctx, "SELECT recovery_state FROM tracker_intake_handled WHERE session_id = ?", rec.ID).Scan(&again); err != nil {
				t.Fatal(err)
			}
			if again != raw {
				t.Fatalf("second startup changed handled row: %s -> %s", raw, again)
			}
			seed.IssueID = "github:acme/demo#2"
			active, err := store.CreateTrackerIntakeSession(ctx, seed, limits)
			if err != nil {
				t.Fatal(err)
			}
			if err := watcher.Poll(ctx); err != nil {
				t.Fatal(err)
			}
			if err := manager.ReconcileStartupSafety(ctx); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRowContext(ctx, "SELECT state FROM tracker_intake_handled WHERE session_id = ?", active.ID).Scan(&state); err != nil {
				t.Fatal(err)
			}
			if state != "pending" {
				t.Fatalf("current daemon claim swept: %s", state)
			}
		})
	}
}

type startupClaimListFailureStore struct {
	*sqlite.Store
	fail bool
}

func (s *startupClaimListFailureStore) ListPendingTrackerIntakeClaims(ctx context.Context) ([]domain.TrackerIntakePendingClaim, error) {
	if s.fail {
		return nil, errors.New("startup claim list unavailable")
	}
	return s.Store.ListPendingTrackerIntakeClaims(ctx)
}
func TestStartupClaimListFailureHoldsWatcherUntilSafeRetry(t *testing.T) {
	ctx := context.Background()
	st := sqlitetest.MustOpen(t)
	if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "demo", RepoOriginURL: "https://github.com/acme/demo.git", Config: domain.ProjectConfig{TrackerIntake: domain.TrackerIntakeConfig{Enabled: true, Assignee: "alice"}}}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	seed := domain.SessionRecord{ProjectID: "demo", IssueID: "github:acme/demo#1", Kind: domain.KindWorker, Harness: domain.HarnessFake, CreatedAt: now, UpdatedAt: now}
	rec, err := st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 3, MaxStartsPerPass: 1})
	if err != nil {
		t.Fatal(err)
	}
	recovery := domain.TrackerIntakeRecoveryReservation{WorkspacePath: "/ws/old", RuntimeLaunchID: "old-launch", RuntimeHandleIDs: []string{"old-runtime"}, DeliveryPossible: true}
	if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, recovery); err != nil {
		t.Fatal(err)
	}
	wrapped := &startupClaimListFailureStore{Store: st, fail: true}
	m := sessionmanager.New(sessionmanager.Deps{Store: wrapped})
	if err := m.ReconcileStartupSafety(ctx); err != nil {
		t.Fatalf("startup should stay available: %v", err)
	}
	tracker := &fakeTracker{issues: []domain.Issue{{ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: "acme/demo#1"}, State: domain.IssueOpen, Assignees: []string{"alice"}}, {ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: "acme/demo#2"}, State: domain.IssueOpen, Assignees: []string{"alice"}}}}
	spawner := &fakeSpawner{}
	watcher := New(singleResolver(tracker), st, spawner, Config{BeforePoll: m.PrepareTrackerIntake, Logger: discardLogger()})
	for range 2 {
		if err := watcher.Poll(ctx); err == nil {
			t.Fatal("watcher ignored failed startup ledger read")
		}
	}
	if len(spawner.calls) != 0 || len(tracker.filters) != 0 {
		t.Fatal("watcher dispatched or contacted the tracker while startup ledger unavailable")
	}
	prior, pending, err := st.GetPendingTrackerIntakeRecovery(ctx, rec.ID)
	if err != nil || !pending || prior.WorkspacePath != recovery.WorkspacePath || prior.RuntimeLaunchID != recovery.RuntimeLaunchID || !prior.DeliveryPossible || prior.Failed != "" {
		t.Fatalf("unread claim changed: %+v pending=%t err=%v", prior, pending, err)
	}
	if _, err := st.CreateSession(ctx, domain.SessionRecord{ProjectID: "demo", Kind: domain.KindWorker, Harness: domain.HarnessFake}); err != nil {
		t.Fatalf("manual start blocked: %v", err)
	}
	wrapped.fail = false
	if err := watcher.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if _, failed, err := st.GetFailedTrackerIntakeRecovery(ctx, rec.ID); err != nil || !failed {
		t.Fatalf("old claim not failed before dispatch: %t %v", failed, err)
	}
	if len(spawner.calls) != 1 || spawner.calls[0].IssueID != "github:acme/demo#2" {
		t.Fatalf("watcher did not reopen safely: %+v", spawner.calls)
	}
	tracker.issues[1].State = domain.IssueDone
	seed.IssueID = "github:acme/demo#3"
	current, err := st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 3, MaxStartsPerPass: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := watcher.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if len(spawner.calls) != 1 {
		t.Fatalf("watcher replayed a handled or closed ticket: %+v", spawner.calls)
	}
	if _, pending, err := st.GetPendingTrackerIntakeRecovery(ctx, current.ID); err != nil || !pending {
		t.Fatalf("retry swept active claim: pending=%t err=%v", pending, err)
	}
}

func TestFailedTrackerCapacityRequiresMatchingTerminalRelease(t *testing.T) {
	for _, tt := range []struct {
		name                                  string
		failed, claim, chat, legacy, wantFree bool
		launch, release, legacyRelease        string
	}{
		{name: "failed matching release", failed: true, claim: true, launch: "launch-current", release: "launch-current"},
		{name: "unrelated exited", launch: "launch-current", release: "launch-current"},
		{name: "failed unproven", failed: true, claim: true, launch: "launch-current"},
		{name: "failed changed generation", failed: true, claim: true, launch: "launch-new", release: "launch-old"},
		{name: "failed empty generation", failed: true, claim: true},
		{name: "failed Chat", failed: true, claim: true, chat: true, launch: "launch-current", release: "launch-current"},
		{name: "successful handled", claim: true, launch: "launch-current", release: "launch-current"},
		{name: "legacy stale", claim: true, legacy: true, launch: "launch-new", release: "launch-new", legacyRelease: "launch-old"},
		{name: "legacy matching", claim: true, legacy: true, launch: "launch-current", release: "launch-current", legacyRelease: "launch-current", wantFree: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			st := sqlitetest.MustOpen(t)
			limits := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
			if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "demo", RepoOriginURL: "https://github.com/acme/demo.git", Config: domain.ProjectConfig{TrackerIntake: domain.TrackerIntakeConfig{Enabled: true, Assignee: "alice", Limits: limits}}}); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			seed := domain.SessionRecord{ProjectID: "demo", IssueID: "github:acme/demo#1", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, Activity: domain.Activity{State: domain.ActivityExited}, CreatedAt: now, UpdatedAt: now, Metadata: domain.SessionMetadata{RuntimeHandleID: "old-runtime", RuntimeLaunchID: tt.launch, RuntimeReleasedLaunchID: tt.release}}
			if tt.chat {
				seed.Mode = domain.SessionModeChat
			}
			if tt.release != "" {
				seed.Metadata.RuntimeLaunchID = tt.release
			}

			var rec domain.SessionRecord
			var err error
			if tt.claim {
				rec, err = st.CreateTrackerIntakeSession(ctx, seed, limits)
			} else {
				rec, err = st.CreateSession(ctx, seed)
			}
			if err != nil {
				t.Fatal(err)
			}
			if tt.release != "" {
				if ok, err := st.SetSessionRuntimeReleased(ctx, rec.ID, tt.release); err != nil || !ok {
					t.Fatalf("record terminal release: ok=%t err=%v", ok, err)
				}
				rec.Metadata.RuntimeLaunchID = tt.launch
				if err := st.UpdateSession(ctx, rec); err != nil {
					t.Fatal(err)
				}
			}

			if tt.claim {
				if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, domain.TrackerIntakeRecoveryReservation{CapacityReleased: tt.legacy, ReleasedRuntimeLaunchID: tt.legacyRelease}); err != nil {
					t.Fatal(err)
				}
				if tt.failed {
					err = st.FailTrackerIntakeSession(ctx, rec.ID, now)
				} else {
					err = st.CommitTrackerIntakeSession(ctx, rec.ID, now)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			tracker := &fakeTracker{issues: []domain.Issue{{ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: "acme/demo#2"}, State: domain.IssueOpen, Assignees: []string{"alice"}}}}
			spawner := &fakeSpawner{}
			if err := New(singleResolver(tracker), st, spawner, Config{Logger: discardLogger()}).Poll(ctx); err != nil {
				t.Fatal(err)
			}
			want := 0
			if tt.wantFree {
				want = 1
			}
			if len(spawner.calls) != want {
				t.Fatalf("starts=%d, want%d under MaxConcurrent1", len(spawner.calls), want)
			}
		})
	}
}

func TestFailedTrackerCapacityIncludesReservedGeneration(t *testing.T) {
	for _, release := range []string{"failed", "legacy", "failed legacy"} {
		for _, reserved := range []string{"", "old-launch", "new-launch", "new-controller"} {
			t.Run(release+"/"+reserved, func(t *testing.T) {
				ctx := context.Background()
				st := sqlitetest.MustOpen(t)
				if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "demo", RepoOriginURL: "https://github.com/acme/demo.git", Config: domain.ProjectConfig{TrackerIntake: domain.TrackerIntakeConfig{Enabled: true, Assignee: "alice", Limits: domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}}}}); err != nil {
					t.Fatal(err)
				}
				now := time.Now().UTC()
				seed := domain.SessionRecord{ProjectID: "demo", Kind: domain.KindWorker, Harness: domain.HarnessFake, CreatedAt: now, UpdatedAt: now}
				limits := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
				seed.IssueID = "github:acme/demo#old"
				seed.Mode = domain.SessionModeTUI
				seed.Activity.State = domain.ActivityExited
				seed.Metadata.RuntimeHandleID, seed.Metadata.RuntimeLaunchID = "old-runtime", "old-launch"
				rec, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
				if err != nil {
					t.Fatal(err)
				}
				if ok, err := st.SetSessionRuntimeReleased(ctx, rec.ID, "old-launch"); err != nil || !ok {
					t.Fatalf("release row: %t %v", ok, err)
				}
				owner := domain.TrackerIntakeRecoveryReservation{RuntimeLaunchID: reserved, CompletedOwners: []domain.TrackerIntakeStoppedOwner{{HandleID: "old-runtime", LaunchID: "old-launch"}}}
				if reserved == "new-controller" {
					owner.RuntimeLaunchID, owner.ControllerGeneration, owner.ControllerPossible = "", reserved, true
				} else if reserved != "" {
					owner.RuntimeHandleIDs = []string{"old-runtime"}
				}
				if release != "failed" {
					owner.CapacityReleased, owner.ReleasedRuntimeLaunchID = true, "old-launch"
					owner.ReleasedRuntimeHandleIDs = []string{"old-runtime"}
				}
				if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, owner); err != nil {
					t.Fatal(err)
				}
				if release == "legacy" {
					err = st.CommitTrackerIntakeSession(ctx, rec.ID, time.Now())
				} else {
					err = st.FailTrackerIntakeSession(ctx, rec.ID, time.Now())
				}
				if err != nil {
					t.Fatal(err)
				}
				wantFree := reserved == "" || reserved == "old-launch"
				tracker := &fakeTracker{issues: []domain.Issue{{ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: "acme/demo#next"}, State: domain.IssueOpen, Assignees: []string{"alice"}}}}
				spawner := &fakeSpawner{}
				if err := New(singleResolver(tracker), st, spawner, Config{Logger: discardLogger()}).Poll(ctx); err != nil {
					t.Fatal(err)
				}
				if (len(spawner.calls) == 1) != wantFree {
					t.Fatalf("starts=%d, wantFree=%t", len(spawner.calls), wantFree)
				}
			})
		}
	}
}
