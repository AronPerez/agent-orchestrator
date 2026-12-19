package trackerintake

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestTicketOwnershipWatcherAdmissionParity(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, row := range []string{"missing", "terminated", "live"} {
			for _, generation := range []string{"matching", "unknown", "replacement", "released", "new controller after release", "empty failed"} {
				t.Run(state+"/"+row+"/"+generation, func(t *testing.T) {
					ctx := context.Background()
					dir := t.TempDir()
					st := sqlitetest.MustOpenAt(t, dir)
					limits := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
					project := domain.ProjectRecord{ID: "demo", RepoOriginURL: "https://github.com/acme/demo.git", Config: domain.ProjectConfig{TrackerIntake: domain.TrackerIntakeConfig{Enabled: true, Assignee: "alice", Limits: limits}}}
					if err := st.UpsertProject(ctx, project); err != nil {
						t.Fatal(err)
					}
					seed := domain.SessionRecord{ProjectID: "demo", IssueID: "github:acme/demo#1", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, CreatedAt: time.Now(), UpdatedAt: time.Now(), Metadata: domain.SessionMetadata{RuntimeHandleID: "row-runtime", RuntimeLaunchID: "row-launch"}}
					owner := domain.TrackerIntakeRecoveryReservation{RuntimeHandleIDs: []string{"row-runtime"}, RuntimeLaunchID: "row-launch"}
					if generation == "unknown" {
						owner.RuntimeLaunchID = ""
					}
					if generation == "replacement" {
						owner.RuntimeLaunchID, owner.RuntimeHandleIDs = "reserved-launch", []string{"reserved-runtime"}
					}
					if generation == "released" || generation == "new controller after release" {
						owner.CapacityReleased, owner.ReleasedRuntimeLaunchID, owner.ReleasedRuntimeHandleIDs = true, "row-launch", []string{"row-runtime"}
						owner.CompletedOwners = []domain.TrackerIntakeStoppedOwner{{HandleID: "row-runtime", LaunchID: "row-launch"}}
					}
					if generation == "new controller after release" {
						owner.ControllerPossible, owner.ControllerGeneration = true, "new-controller"
					}
					if generation == "empty failed" {
						seed.Metadata, owner = domain.SessionMetadata{}, domain.TrackerIntakeRecoveryReservation{}
					}
					rec, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
					if err != nil {
						t.Fatal(err)
					}
					if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, owner); err != nil {
						t.Fatal(err)
					}
					db, err := sql.Open("sqlite", filepath.Join(dir, "ao.db"))
					if err != nil {
						t.Fatal(err)
					}
					defer db.Close()
					if row == "missing" {
						if _, err := db.ExecContext(ctx, `DELETE FROM sessions WHERE id=?`, rec.ID); err != nil {
							t.Fatal(err)
						}
					}
					if row == "terminated" {
						rec.IsTerminated = true
						if err := st.UpdateSession(ctx, rec); err != nil {
							t.Fatal(err)
						}
					}
					if state == "failed" {
						if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET state='handled',recovery_state=json_set(recovery_state,'$.failed','interrupted') WHERE session_id=?`, rec.ID); err != nil {
							t.Fatal(err)
						}
					}
					var before string
					if err := db.QueryRowContext(ctx, `SELECT recovery_state FROM tracker_intake_handled WHERE session_id=?`, rec.ID).Scan(&before); err != nil {
						t.Fatal(err)
					}
					tracker := &fakeTracker{issues: []domain.Issue{{ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: "acme/demo#2"}, State: domain.IssueOpen, Assignees: []string{"alice"}}}}
					spawner := &fakeSpawner{}
					watcher := New(singleResolver(tracker), st, spawner, Config{Logger: discardLogger()})
					if err := watcher.Poll(ctx); err != nil {
						t.Fatal(err)
					}
					free := generation == "released" || (generation == "empty failed" && state == "failed")
					if (len(spawner.calls) == 1) != free {
						t.Errorf("watcher calls=%d free=%t", len(spawner.calls), free)
					}
					seed.IssueID, seed.Metadata = "github:acme/demo#2", domain.SessionMetadata{}
					_, err = st.CreateTrackerIntakeSession(ctx, seed, limits)
					if free && err != nil {
						t.Errorf("transaction refused proved release: %v", err)
					}
					if !free && !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
						t.Errorf("transaction admitted possible owner: %v", err)
					}
					var after string
					if err := db.QueryRowContext(ctx, `SELECT recovery_state FROM tracker_intake_handled WHERE session_id=?`, rec.ID).Scan(&after); err != nil {
						t.Fatal(err)
					}
					if before != after {
						t.Fatal("poll changed ownership")
					}
					var original domain.TrackerIntakeRecoveryReservation
					if err := json.Unmarshal([]byte(after), &original); err != nil {
						t.Fatal(err)
					}
				})
			}
		}
	}
}

func TestTicketOwnershipStartupReadRetryExcludesNewStarts(t *testing.T) {
	ctx := context.Background()
	st := sqlitetest.MustOpen(t)
	if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "demo"}); err != nil {
		t.Fatal(err)
	}
	limits := domain.AutomatedSessionLimits{MaxConcurrent: 3, MaxStartsPerPass: 2}
	seed := domain.SessionRecord{ProjectID: "demo", IssueID: "github:acme/demo#1", Kind: domain.KindWorker, Harness: domain.HarnessFake, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	old, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
	if err != nil {
		t.Fatal(err)
	}
	wrapped := &startupClaimListFailureStore{Store: st, fail: true}
	m := sessionmanager.New(sessionmanager.Deps{Store: wrapped})
	if err := m.PrepareTrackerIntake(ctx); err == nil {
		t.Fatal("unreadable list admitted dispatch")
	}
	seed.IssueID, seed.CreatedAt = "github:acme/demo#2", time.Now()
	current, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
	if err != nil {
		t.Fatal(err)
	}
	wrapped.fail = false
	for range 2 {
		if err := m.PrepareTrackerIntake(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, failed, err := st.GetFailedTrackerIntakeRecovery(ctx, old.ID); err != nil || !failed {
		t.Fatalf("old start not settled: %t %v", failed, err)
	}
	if _, pending, err := st.GetPendingTrackerIntakeRecovery(ctx, current.ID); err != nil || !pending {
		t.Fatalf("this process's new start swept: %t %v", pending, err)
	}
}

func TestTicketOwnershipSuccessfulClaimCompatibility(t *testing.T) {
	for _, row := range []string{"missing", "terminated", "live", "liveExited", "liveChat", "stale", "matching"} {
		t.Run(row, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			st := sqlitetest.MustOpenAt(t, dir)
			limits := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
			err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "demo", RepoOriginURL: "https://github.com/acme/demo.git", Config: domain.ProjectConfig{TrackerIntake: domain.TrackerIntakeConfig{Enabled: true, Assignee: "alice", Limits: limits}}})
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			if _, err = st.CreateSession(ctx, domain.SessionRecord{ProjectID: "demo", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, CreatedAt: now, UpdatedAt: now, Activity: domain.Activity{State: domain.ActivityIdle}}); err != nil {
				t.Fatal(err)
			}
			seed := domain.SessionRecord{ProjectID: "demo", IssueID: "github:acme/demo#1", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, CreatedAt: now, UpdatedAt: now, Activity: domain.Activity{State: domain.ActivityIdle}, Metadata: domain.SessionMetadata{RuntimeLaunchID: "A", RuntimeHandleID: "a"}}
			if row == "liveChat" {
				seed.Mode = domain.SessionModeChat
				seed.Metadata = domain.SessionMetadata{ControllerGeneration: "chat"}
			}
			if row == "liveExited" {
				seed.Activity.State = domain.ActivityExited
			}
			rec, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
			if err != nil {
				t.Fatal(err)
			}
			proof := domain.TrackerIntakeRecoveryReservation{RuntimeLaunchID: "A", RuntimeHandleIDs: []string{"a"}, DeliveryPossible: true}
			if row == "matching" || row == "stale" {
				proof.CapacityReleased = true
				proof.ReleasedRuntimeLaunchID = "A"
				proof.ReleasedRuntimeHandleIDs = []string{"a"}
			}
			if row == "liveChat" {
				proof = domain.TrackerIntakeRecoveryReservation{ControllerGeneration: "chat", ControllerPossible: true, DeliveryPossible: true}
			}
			if err = st.ReserveTrackerIntakeRecovery(ctx, rec.ID, proof); err != nil {
				t.Fatal(err)
			}
			if err = st.CommitTrackerIntakeSession(ctx, rec.ID, now); err != nil {
				t.Fatal(err)
			}
			if row == "missing" {
				seed.IssueID = ""
				if _, err = st.CreateSession(ctx, seed); err != nil {
					t.Fatal(err)
				}
				db, err := sql.Open("sqlite", filepath.Join(dir, "ao.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				if _, err = db.ExecContext(ctx, "DELETE FROM sessions WHERE id=?", rec.ID); err != nil {
					t.Fatal(err)
				}
			}
			if row == "terminated" || row == "stale" {
				rec.IsTerminated = row == "terminated"
				if row == "stale" {
					rec.Metadata.RuntimeLaunchID = "B"
				}
				if err = st.UpdateSession(ctx, rec); err != nil {
					t.Fatal(err)
				}
			}
			if row == "liveExited" {
				if ok, e := st.SetSessionRuntimeReleased(ctx, rec.ID, "A"); e != nil || !ok {
					t.Fatal(e)
				}
			}
			if s, ok, e := st.GetSession(ctx, rec.ID); e != nil || ok != (row != "missing") || s.IsTerminated != (row == "terminated") {
				t.Fatalf("inconsistent fixture %v %v %v", e, ok, s.IsTerminated)
			}
			tr := &fakeTracker{issues: []domain.Issue{{ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: "acme/demo#2"}, State: domain.IssueOpen, Assignees: []string{"alice"}}}}
			srv := &fakeSpawner{}
			if err = New(singleResolver(tr), st, srv, Config{Logger: discardLogger()}).Poll(ctx); err != nil {
				t.Fatal(err)
			}
			wantFree := row == "terminated" || row == "missing" || row == "matching"
			if (len(srv.calls) == 1) != wantFree {
				t.Errorf("watcher requested %d starts, want free=%t", len(srv.calls), wantFree)
			}
			seed.IssueID = "github:acme/demo#2"
			_, err = st.CreateTrackerIntakeSession(ctx, seed, limits)
			if (wantFree && err != nil) || (!wantFree && !errors.Is(err, ports.ErrAutomatedSessionCapacity)) {
				t.Errorf("want free=%t err=%v", wantFree, err)
			}
		})
	}
}

func TestTicketOwnershipNamedReleaseProofs(t *testing.T) {
	for _, proof := range []string{"recorded runtime", "completed teardown", "exited released row", "recorded Chat stop", "legacy stopped"} {
		for _, variant := range []string{"matching", "missing", "stale", "extra owner", "replacement", "independently proved replacement"} {
			for _, state := range []string{"pending", "failed"} {
				t.Run(proof+"/"+variant+"/"+state, func(t *testing.T) {
					ctx := context.Background()
					dir := t.TempDir()
					st := sqlitetest.MustOpenAt(t, dir)
					limits := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
					if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "demo", RepoOriginURL: "https://github.com/acme/demo.git", Config: domain.ProjectConfig{TrackerIntake: domain.TrackerIntakeConfig{Enabled: true, Assignee: "alice", Limits: limits}}}); err != nil {
						t.Fatal(err)
					}
					seed := domain.SessionRecord{ProjectID: "demo", IssueID: "github:acme/demo#1", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, Activity: domain.Activity{State: domain.ActivityIdle}, CreatedAt: time.Now(), UpdatedAt: time.Now()}
					rec, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
					if err != nil {
						t.Fatal(err)
					}
					rec.Metadata = domain.SessionMetadata{RuntimeHandleID: "a", RuntimeLaunchID: "A"}
					owner := domain.TrackerIntakeRecoveryReservation{RuntimeLaunchID: "A", RuntimeHandleIDs: []string{"a"}, DeliveryPossible: true}
					switch proof {
					case "recorded runtime":
						owner.CapacityReleased = true
						owner.ReleasedRuntimeLaunchID = "A"
						owner.ReleasedRuntimeHandleIDs = []string{"a"}
					case "completed teardown":
						owner.RuntimeTeardownCompletedLaunchID = "A"
						owner.RuntimeTeardownCompletedHandleIDs = []string{"a"}
					case "exited released row":
						owner.CapacityReleased = true
						owner.ReleasedRuntimeLaunchID = "older"
						owner.ReleasedRuntimeHandleIDs = []string{"older"}
						rec.Activity.State = domain.ActivityExited
						rec.Metadata.RuntimeReleasedLaunchID = "A"
					case "recorded Chat stop":
						rec.Mode = domain.SessionModeChat
						rec.Metadata = domain.SessionMetadata{ControllerGeneration: "chat-A"}
						owner = domain.TrackerIntakeRecoveryReservation{ControllerPossible: true, ControllerGeneration: "chat-A", CapacityReleased: true, ReleasedControllerGeneration: "chat-A", DeliveryPossible: true}
					case "legacy stopped":
						rec.Metadata = domain.SessionMetadata{}
						owner.CapacityReleased = true
					}
					if proof == "recorded runtime" || proof == "completed teardown" {
						owner.CompletedOwners = []domain.TrackerIntakeStoppedOwner{{HandleID: "a", LaunchID: "A"}}
					}
					if proof == "recorded Chat stop" {
						owner.CompletedOwners = []domain.TrackerIntakeStoppedOwner{{Controller: "chat-A"}}
					}
					switch variant {
					case "missing":
						owner.CompletedOwners = nil
						owner.CapacityReleased = false
						owner.ReleasedRuntimeLaunchID = ""
						owner.ReleasedRuntimeHandleIDs = nil
						owner.RuntimeTeardownCompletedLaunchID = ""
						owner.RuntimeTeardownCompletedHandleIDs = nil
						owner.ReleasedControllerGeneration = ""
						rec.Metadata.RuntimeReleasedLaunchID = ""
					case "stale":
						owner.CompletedOwners = nil
						switch proof {
						case "recorded runtime":
							owner.ReleasedRuntimeLaunchID = "older"
						case "completed teardown":
							owner.RuntimeTeardownCompletedLaunchID = "older"
						case "exited released row":
							rec.Metadata.RuntimeReleasedLaunchID = "older"
						case "recorded Chat stop":
							owner.ReleasedControllerGeneration = "older"
						case "legacy stopped":
							rec.Metadata = domain.SessionMetadata{RuntimeHandleID: "other", RuntimeLaunchID: "older"}
						}
					case "extra owner":
						if proof == "recorded Chat stop" {
							owner.RuntimeLaunchID = "A"
							owner.RuntimeHandleIDs = []string{"a"}
						} else {
							owner.RuntimeHandleIDs = append(owner.RuntimeHandleIDs, "unproved")
						}
					case "replacement", "independently proved replacement":
						rec.Mode = domain.SessionModeTUI
						rec.Metadata = domain.SessionMetadata{RuntimeHandleID: "b", RuntimeLaunchID: "B"}
						if variant == "independently proved replacement" {
							owner.CompletedOwners = []domain.TrackerIntakeStoppedOwner{{HandleID: "a", LaunchID: "A"}, {HandleID: "b", LaunchID: "B"}, {HandleID: "older", LaunchID: "older"}, {Controller: "chat-A"}}
							if proof == "exited released row" {
								rec.Activity.State = domain.ActivityExited
								rec.Metadata.RuntimeReleasedLaunchID = "B"
								owner.RuntimeTeardownCompletedLaunchID = "A"
								owner.RuntimeTeardownCompletedHandleIDs = []string{"a"}
							} else {
								owner.CapacityReleased = true
								owner.ReleasedRuntimeLaunchID = "B"
								owner.ReleasedRuntimeHandleIDs = []string{"b"}
								if proof != "recorded Chat stop" {
									owner.RuntimeTeardownCompletedLaunchID = "A"
									owner.RuntimeTeardownCompletedHandleIDs = []string{"a"}
								}
							}
						}
					}
					if err = st.UpdateSession(ctx, rec); err != nil {
						t.Fatal(err)
					}
					if rec.Metadata.RuntimeReleasedLaunchID != "" && rec.Metadata.RuntimeReleasedLaunchID == rec.Metadata.RuntimeLaunchID {
						if ok, e := st.SetSessionRuntimeReleased(ctx, rec.ID, rec.Metadata.RuntimeLaunchID); e != nil || !ok {
							t.Fatalf("released row proof: %t %v", ok, e)
						}
					}
					if err = st.ReserveTrackerIntakeRecovery(ctx, rec.ID, owner); err != nil {
						t.Fatal(err)
					}
					if state == "failed" {
						if err = st.FailTrackerIntakeSession(ctx, rec.ID, time.Now()); err != nil {
							t.Fatal(err)
						}
					}
					free := variant == "independently proved replacement" || (variant == "matching" && (proof == "recorded runtime" || proof == "completed teardown" || proof == "recorded Chat stop" || (proof == "legacy stopped" && state == "pending")))
					tr := &fakeTracker{issues: []domain.Issue{{ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: "acme/demo#2"}, State: domain.IssueOpen, Assignees: []string{"alice"}}}}
					sp := &fakeSpawner{}
					if err = New(singleResolver(tr), st, sp, Config{Logger: discardLogger()}).Poll(ctx); err != nil {
						t.Fatal(err)
					}
					if (len(sp.calls) == 1) != free {
						t.Errorf("watcher calls=%d free=%t", len(sp.calls), free)
					}
					seed.IssueID = "github:acme/demo#2"
					next, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
					if (free && err != nil) || (!free && !errors.Is(err, ports.ErrAutomatedSessionCapacity)) {
						t.Errorf("transaction free=%t: %v", free, err)
					}
					if err == nil && next.ID == rec.ID {
						t.Fatal("released ledger ID reused")
					}
					seed.IssueID = rec.IssueID
					if _, err = st.CreateTrackerIntakeSession(ctx, seed, limits); !errors.Is(err, ports.ErrTrackerIntakeActive) && !errors.Is(err, ports.ErrTrackerIntakeHandled) {
						t.Fatalf("ticket replay: %v", err)
					}
				})
			}
		}
	}
}

type ticketOwnershipSpawner func(context.Context, ports.SpawnConfig) (domain.Session, int, int, error)

func (s ticketOwnershipSpawner) Spawn(ctx context.Context, cfg ports.SpawnConfig) (domain.Session, int, int, error) {
	return s(ctx, cfg)
}

func TestTicketOwnershipUnknownOwnerSpareCapacityAndDiagnostic(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, row := range []string{"missing", "terminated", "live"} {
			for _, limit := range []domain.AutomatedSessionLimits{{MaxConcurrent: 2, MaxStartsPerPass: 2}, {MaxConcurrent: 3, MaxStartsPerPass: 1}} {
				t.Run(fmt.Sprintf("%s/%s/concurrent%d/pass%d", state, row, limit.MaxConcurrent, limit.MaxStartsPerPass), func(t *testing.T) {
					ctx := context.Background()
					st := sqlitetest.MustOpen(t)
					if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "demo", RepoOriginURL: "https://github.com/acme/demo.git", Config: domain.ProjectConfig{TrackerIntake: domain.TrackerIntakeConfig{Enabled: true, Assignee: "alice", Limits: limit}}}); err != nil {
						t.Fatal(err)
					}
					seed := domain.SessionRecord{ProjectID: "demo", IssueID: "github:acme/demo#1", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, Activity: domain.Activity{State: domain.ActivityIdle}, CreatedAt: time.Now(), UpdatedAt: time.Now()}
					rec, err := st.CreateTrackerIntakeSession(ctx, seed, limit)
					if err != nil {
						t.Fatal(err)
					}
					if row == "missing" {
						if deleted, e := st.DeleteSession(ctx, rec.ID); e != nil || !deleted {
							t.Fatalf("delete=%t %v", deleted, e)
						}
						if _, found, e := st.GetSession(ctx, rec.ID); e != nil || found {
							t.Fatalf("missing row found=%t %v", found, e)
						}
					} else {
						rec.Metadata = domain.SessionMetadata{RuntimeHandleID: "row", RuntimeLaunchID: "row-launch"}
						rec.IsTerminated = row == "terminated"
						if err = st.UpdateSession(ctx, rec); err != nil {
							t.Fatal(err)
						}
					}
					if err = st.ReserveTrackerIntakeRecovery(ctx, rec.ID, domain.TrackerIntakeRecoveryReservation{RuntimeHandleIDs: []string{"unknown-one", "unknown-two"}, DeliveryPossible: true}); err != nil {
						t.Fatal(err)
					}
					if state == "failed" {
						if err = st.FailTrackerIntakeSession(ctx, rec.ID, time.Now()); err != nil {
							t.Fatal(err)
						}
					}
					tracker := &fakeTracker{}
					for _, n := range []string{"1", "2", "3", "4"} {
						tracker.issues = append(tracker.issues, domain.Issue{ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: "acme/demo#" + n}, State: domain.IssueOpen, Assignees: []string{"alice"}})
					}
					var log bytes.Buffer
					var admitted []domain.SessionRecord
					attempts := 0
					spawn := ticketOwnershipSpawner(func(ctx context.Context, cfg ports.SpawnConfig) (domain.Session, int, int, error) {
						attempts++
						next := seed
						next.IssueID = cfg.IssueID
						r, e := st.CreateTrackerIntakeSession(ctx, next, *cfg.TrackerIntakeLimits)
						if e == nil {
							admitted = append(admitted, r)
						}
						return domain.Session{}, 0, 0, e
					})
					observer := New(singleResolver(tracker), st, spawn, Config{Logger: slog.New(slog.NewJSONHandler(&log, nil))})
					if err = observer.Poll(ctx); err != nil {
						t.Fatal(err)
					}
					if len(admitted) != 1 || attempts != 1 {
						t.Fatalf("unknown two-handle owner costs one slot, wanted one admission, got %d, attempts %d", len(admitted), attempts)
					}
					if admitted[0].ID == rec.ID || admitted[0].IssueID == rec.IssueID {
						t.Fatal("reused ledger ID or replayed held ticket")
					}
					if limit.MaxConcurrent == 3 {
						next := seed
						next.IssueID = "github:acme/demo#3"
						r, e := st.CreateTrackerIntakeSession(ctx, next, limit)
						if e != nil || r.ID == rec.ID {
							t.Fatalf("spare transactional admission failed: %q %v", r.ID, e)
						}
					}
					if err = observer.Poll(ctx); err != nil {
						t.Fatal(err)
					}
					if len(admitted) != 1 || attempts != 1 {
						t.Fatalf("watcher attempted %d starts at true limit", attempts)
					}
					seed.IssueID = "github:acme/demo#4"
					if _, err = st.CreateTrackerIntakeSession(ctx, seed, limit); !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
						t.Fatalf("transaction over-admitted: %v", err)
					}
					events := 0
					for _, line := range bytes.Split(log.Bytes(), []byte("\n")) {
						var event map[string]any
						if json.Unmarshal(line, &event) == nil && event["project"] == "demo" && event["ticket"] == string(rec.IssueID) && event["sessionID"] == string(rec.ID) {
							events++
						}
					}
					if events != 1 {
						t.Errorf("held owner needs one default-visible structured event with project/ticket/sessionID, got %d: %s", events, log.String())
					}
				})
			}
		}
	}
}

func TestTicketOwnershipLegacyAliasPreservesReleasedIdentity(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, row := range []string{"missing", "terminated", "live"} {
			for _, generation := range []string{"released"} {
				t.Run(state+"/"+row+"/"+generation, func(t *testing.T) {
					ctx := context.Background()
					dir := t.TempDir()
					st := sqlitetest.MustOpenAt(t, dir)
					limits := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
					err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "demo", RepoOriginURL: "https://github.com/acme/demo.git", Config: domain.ProjectConfig{TrackerIntake: domain.TrackerIntakeConfig{Enabled: true, Assignee: "alice", Limits: limits}}})
					if err != nil {
						t.Fatal(err)
					}
					now := time.Now().UTC()
					seed := domain.SessionRecord{ProjectID: "demo", IssueID: "github:ACME/Demo#1", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, CreatedAt: now, UpdatedAt: now, Activity: domain.Activity{State: domain.ActivityIdle}, Metadata: domain.SessionMetadata{RuntimeLaunchID: "A", RuntimeHandleID: "host-A"}}
					if row == "missing" {
						seed.Metadata = domain.SessionMetadata{}
					}
					rec, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
					if err != nil {
						t.Fatal(err)
					}
					if row == "missing" {
						if deleted, err := st.DeleteSession(ctx, rec.ID); err != nil || !deleted {
							t.Fatalf("delete fixture=%v err=%v", deleted, err)
						}
					}
					if row == "terminated" {
						rec.IsTerminated = true
						if err = st.UpdateSession(ctx, rec); err != nil {
							t.Fatal(err)
						}
					}
					actual, found, readErr := st.GetSession(ctx, rec.ID)
					if readErr != nil || found != (row != "missing") || actual.IsTerminated != (row == "terminated") {
						t.Fatalf("wrong fixture: %v %v %v", found, actual.IsTerminated, readErr)
					}
					r := domain.TrackerIntakeRecoveryReservation{RuntimeLaunchID: "A", RuntimeHandleIDs: []string{"host-A"}, DeliveryPossible: true}
					switch generation {
					case "unknown":
						r.RuntimeLaunchID = ""
					case "replaced":
						r.RuntimeLaunchID = "B"
						r.RuntimeHandleIDs = []string{"host-B"}
					case "released", "stale", "extra", "chat":
						r.CompletedOwners = []domain.TrackerIntakeStoppedOwner{{HandleID: "host-A", LaunchID: "A"}}
						r.CapacityReleased = true
						r.ReleasedRuntimeLaunchID = "A"
						r.ReleasedRuntimeHandleIDs = []string{"host-A"}
						if generation == "stale" {
							r.RuntimeLaunchID = "B"
							r.RuntimeHandleIDs = []string{"host-B"}
						}
						if generation == "extra" {
							r.RuntimeHandleIDs = append(r.RuntimeHandleIDs, "host-B")
						}
						if generation == "chat" {
							r.ControllerPossible = true
							r.ControllerGeneration = "chat-B"
						}
					}
					if err = st.ReserveTrackerIntakeRecovery(ctx, rec.ID, r); err != nil {
						t.Fatal(err)
					}
					if state == "failed" {
						db, err := sql.Open("sqlite", filepath.Join(dir, "ao.db"))
						if err != nil {
							t.Fatal(err)
						}
						defer db.Close()
						if _, err = db.ExecContext(ctx, "UPDATE tracker_intake_handled SET state='handled',recovery_state=json_set(recovery_state,'$.failed','start interrupted') WHERE session_id=?", rec.ID); err != nil {
							t.Fatal(err)
						}
					}
					tr := &fakeTracker{issues: []domain.Issue{{ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: "acme/demo#1"}, State: domain.IssueOpen, Assignees: []string{"alice"}}, {ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: "acme/demo#2"}, State: domain.IssueOpen, Assignees: []string{"alice"}}}}
					srv := &fakeSpawner{}
					if err = New(singleResolver(tr), st, srv, Config{Logger: discardLogger()}).Poll(ctx); err != nil {
						t.Fatal(err)
					}
					wantFree := generation == "released"
					if (len(srv.calls) == 1) != wantFree {
						t.Errorf("watcher requested %d new starts, want free=%t", len(srv.calls), wantFree)
					}
					if _, err = st.CreateTrackerIntakeSession(ctx, seed, limits); !errors.Is(err, ports.ErrTrackerIntakeActive) && !errors.Is(err, ports.ErrTrackerIntakeHandled) {
						t.Errorf("replay guard: %v", err)
					}
					seed.IssueID = "github:acme/demo#2"
					issued, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
					if !wantFree {
						if !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
							t.Errorf("1 slot admission: %s err=%v", issued.ID, err)
							return
						}
						limits.MaxConcurrent = 2
						issued, err = st.CreateTrackerIntakeSession(ctx, seed, limits)
					}
					if err != nil || issued.ID == rec.ID {
						t.Errorf("spare slot admission: %s err=%v", issued.ID, err)
					}
				})
			}
		}
	}
}

func TestTicketOwnershipLegacyProofRejectsConflictingEvidence(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, row := range []string{"live"} {
			for _, generation := range []string{"released", "other-handle", "other-teardown", "blank-handle"} {
				t.Run(state+"/"+row+"/"+generation, func(t *testing.T) {
					ctx := context.Background()
					dir := t.TempDir()
					st := sqlitetest.MustOpenAt(t, dir)
					limits := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
					err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "demo", RepoOriginURL: "https://github.com/acme/demo.git", Config: domain.ProjectConfig{TrackerIntake: domain.TrackerIntakeConfig{Enabled: true, Assignee: "alice", Limits: limits}}})
					if err != nil {
						t.Fatal(err)
					}
					now := time.Now().UTC()
					seed := domain.SessionRecord{ProjectID: "demo", IssueID: "github:acme/demo#1", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, CreatedAt: now, UpdatedAt: now, Activity: domain.Activity{State: domain.ActivityIdle}, Metadata: domain.SessionMetadata{}}
					if row == "missing" {
						seed.Metadata = domain.SessionMetadata{}
					}
					rec, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
					if err != nil {
						t.Fatal(err)
					}
					if row == "missing" {
						if deleted, err := st.DeleteSession(ctx, rec.ID); err != nil || !deleted {
							t.Fatalf("delete fixture=%v err=%v", deleted, err)
						}
					}
					if row == "terminated" {
						rec.IsTerminated = true
						if err = st.UpdateSession(ctx, rec); err != nil {
							t.Fatal(err)
						}
					}
					actual, found, readErr := st.GetSession(ctx, rec.ID)
					if readErr != nil || found != (row != "missing") || actual.IsTerminated != (row == "terminated") {
						t.Fatalf("wrong fixture: %v %v %v", found, actual.IsTerminated, readErr)
					}
					r := domain.TrackerIntakeRecoveryReservation{RuntimeLaunchID: "A", RuntimeHandleIDs: []string{"host-A"}, DeliveryPossible: true}
					r.CapacityReleased = true
					switch generation {
					case "other-handle":
						r.ReleasedRuntimeHandleIDs = []string{"host-older"}
					case "other-teardown":
						r.RuntimeTeardownCompletedHandleIDs = []string{"host-older"}
						r.RuntimeTeardownCompletedLaunchID = "older"
					case "blank-handle":
						r.RuntimeHandleIDs = nil
					}
					if err = st.ReserveTrackerIntakeRecovery(ctx, rec.ID, r); err != nil {
						t.Fatal(err)
					}
					if state == "failed" {
						db, err := sql.Open("sqlite", filepath.Join(dir, "ao.db"))
						if err != nil {
							t.Fatal(err)
						}
						defer db.Close()
						if _, err = db.ExecContext(ctx, "UPDATE tracker_intake_handled SET state='handled',recovery_state=json_set(recovery_state,'$.failed','start interrupted') WHERE session_id=?", rec.ID); err != nil {
							t.Fatal(err)
						}
					}
					tr := &fakeTracker{issues: []domain.Issue{{ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: "acme/demo#2"}, State: domain.IssueOpen, Assignees: []string{"alice"}}}}
					srv := &fakeSpawner{}
					if err = New(singleResolver(tr), st, srv, Config{Logger: discardLogger()}).Poll(ctx); err != nil {
						t.Fatal(err)
					}
					wantFree := generation == "released" && state == "pending"
					if (len(srv.calls) == 1) != wantFree {
						t.Errorf("watcher requested %d new starts, want free=%t", len(srv.calls), wantFree)
					}
					if _, err = st.CreateTrackerIntakeSession(ctx, seed, limits); !errors.Is(err, ports.ErrTrackerIntakeActive) && !errors.Is(err, ports.ErrTrackerIntakeHandled) {
						t.Errorf("replay guard: %v", err)
					}
					seed.IssueID = "github:acme/demo#2"
					issued, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
					if !wantFree {
						if !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
							t.Errorf("1 slot admission: %s err=%v", issued.ID, err)
							return
						}
						limits.MaxConcurrent = 2
						issued, err = st.CreateTrackerIntakeSession(ctx, seed, limits)
					}
					if err != nil || issued.ID == rec.ID {
						t.Errorf("spare slot admission: %s err=%v", issued.ID, err)
					}
				})
			}
		}
	}
}

func TestTicketOwnershipLegacyRowReleaseRequiresSoleMatchingHandle(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, variant := range []string{"matching", "stale", "extra handle", "row replacement", "controller", "missing handle"} {
			t.Run(state+"/"+variant, func(t *testing.T) {
				ctx := context.Background()
				st := sqlitetest.MustOpen(t)
				limits := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
				if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "demo", RepoOriginURL: "https://github.com/acme/demo.git", Config: domain.ProjectConfig{TrackerIntake: domain.TrackerIntakeConfig{Enabled: true, Assignee: "alice", Limits: limits}}}); err != nil {
					t.Fatal(err)
				}
				seed := domain.SessionRecord{ProjectID: "demo", IssueID: "github:acme/demo#1", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, Activity: domain.Activity{State: domain.ActivityExited}, CreatedAt: time.Now(), UpdatedAt: time.Now(), Metadata: domain.SessionMetadata{RuntimeHandleID: "a", RuntimeLaunchID: "A"}}
				if variant == "row replacement" {
					seed.Metadata.RuntimeLaunchID = "B"
				}
				if variant == "missing handle" {
					seed.Metadata.RuntimeHandleID = ""
				}
				rec, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
				if err != nil {
					t.Fatal(err)
				}
				owner := domain.TrackerIntakeRecoveryReservation{RuntimeHandleIDs: []string{"a"}, RuntimeLaunchID: "A", CapacityReleased: true, ReleasedRuntimeLaunchID: "A"}
				if variant == "matching" {
					owner.CompletedOwners = []domain.TrackerIntakeStoppedOwner{{HandleID: "a", LaunchID: "A"}}
				}
				switch variant {
				case "stale":
					owner.ReleasedRuntimeLaunchID = "older"
				case "extra handle":
					owner.RuntimeHandleIDs = append(owner.RuntimeHandleIDs, "unknown")
				case "row replacement":
				case "missing handle":
					owner.RuntimeHandleIDs = []string{""}
				case "controller":
					owner.ControllerPossible = true
					owner.ControllerGeneration = "unproved"
				}
				actual, found, e := st.GetSession(ctx, rec.ID)
				if e != nil || !found || actual.Metadata.RuntimeLaunchID != seed.Metadata.RuntimeLaunchID || actual.Metadata.RuntimeHandleID != seed.Metadata.RuntimeHandleID {
					t.Fatalf("invalid owner fixture: %+v %t %v", actual, found, e)
				}
				if err = st.ReserveTrackerIntakeRecovery(ctx, rec.ID, owner); err != nil {
					t.Fatal(err)
				}
				if state == "failed" {
					if err = st.FailTrackerIntakeSession(ctx, rec.ID, time.Now()); err != nil {
						t.Fatal(err)
					}
				}
				tracker := &fakeTracker{issues: []domain.Issue{{ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: "acme/demo#2"}, State: domain.IssueOpen, Assignees: []string{"alice"}}}}
				spawner := &fakeSpawner{}
				if err = New(singleResolver(tracker), st, spawner, Config{Logger: discardLogger()}).Poll(ctx); err != nil {
					t.Fatal(err)
				}
				free := variant == "matching"
				if (len(spawner.calls) == 1) != free {
					t.Errorf("watcher free=%t starts=%d", free, len(spawner.calls))
				}
				seed.IssueID = "github:acme/demo#2"
				_, err = st.CreateTrackerIntakeSession(ctx, seed, limits)
				if (free && err != nil) || (!free && !errors.Is(err, ports.ErrAutomatedSessionCapacity)) {
					t.Errorf("transaction free=%t: %v", free, err)
				}
			})
		}
	}
}

type upgradeOwnershipRuntime struct {
	ports.Runtime
	probes     map[string]int
	hostChecks map[string]int
}

func (r *upgradeOwnershipRuntime) ProbeFencedRuntime(_ context.Context, ref ports.FencedRuntimeRef) ports.FencedProbeResult {
	r.probes[ref.Handle.ID+"/"+ref.Generation]++
	return ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactExited}
}

func (r *upgradeOwnershipRuntime) IsAlive(_ context.Context, h ports.RuntimeHandle) (bool, error) {
	r.hostChecks[h.ID]++
	return h.ID == "retained", nil
}

func TestTicketReleaseOrderingUpgradePersistsEachOwner(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := sqlitetest.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	limits := domain.AutomatedSessionLimits{MaxConcurrent: 2, MaxStartsPerPass: 2}
	if err = st.UpsertProject(ctx, domain.ProjectRecord{ID: "demo", RepoOriginURL: "https://github.com/acme/demo.git", Config: domain.ProjectConfig{TrackerIntake: domain.TrackerIntakeConfig{Enabled: true, Assignee: "alice", Limits: limits}}}); err != nil {
		t.Fatal(err)
	}
	type fixture struct {
		rec            domain.SessionRecord
		handle, launch string
		cleared        bool
	}
	var fixtures []fixture
	for i, variant := range []string{"pending missing", "failed missing", "failed terminated", "pending live", "failed live", "retained", "unknown", "bare launch", "empty"} {
		now := time.Now().Add(-time.Hour)
		seed := domain.SessionRecord{ProjectID: "demo", IssueID: domain.IssueID(fmt.Sprintf("github:acme/demo#%d", i+1)), Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, Activity: domain.Activity{State: domain.ActivityExited}, CreatedAt: now, UpdatedAt: now}
		rec, e := st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 20, MaxStartsPerPass: 20})
		if e != nil {
			t.Fatal(e)
		}
		handle, launch := fmt.Sprintf("host%d", i), fmt.Sprintf("launch%d", i)
		missing := variant == "pending missing" || variant == "failed missing" || variant == "unknown" || variant == "bare launch"
		if missing {
			if deleted, e := st.DeleteSession(ctx, rec.ID); e != nil || !deleted {
				t.Fatalf("delete=%t %v", deleted, e)
			}
			if _, found, e := st.GetSession(ctx, rec.ID); e != nil || found {
				t.Fatalf("missing row found=%t %v", found, e)
			}
		} else if variant != "empty" && variant != "bare launch" {
			if variant == "retained" {
				handle = "retained"
			}
			rec.Metadata = domain.SessionMetadata{RuntimeHandleID: handle, RuntimeLaunchID: launch}
			rec.IsTerminated = variant == "failed terminated"
			if e = st.UpdateSession(ctx, rec); e != nil {
				t.Fatal(e)
			}
		}
		r := domain.TrackerIntakeRecoveryReservation{RuntimeLaunchID: launch, RuntimeHandleIDs: []string{handle}, CapacityReleased: true, ReleasedRuntimeLaunchID: launch}
		if variant == "unknown" {
			r = domain.TrackerIntakeRecoveryReservation{DeliveryPossible: true, CapacityReleased: true}
		}
		if variant == "bare launch" {
			r = domain.TrackerIntakeRecoveryReservation{CapacityReleased: true, ReleasedRuntimeLaunchID: launch}
		}
		if variant == "empty" {
			r = domain.TrackerIntakeRecoveryReservation{}
		}
		if e = st.ReserveTrackerIntakeRecovery(ctx, rec.ID, r); e != nil {
			t.Fatal(e)
		}
		if variant != "pending missing" && variant != "pending live" {
			if e = st.FailTrackerIntakeSession(ctx, rec.ID, time.Now()); e != nil {
				t.Fatal(e)
			}
		}
		fixtures = append(fixtures, fixture{rec: rec, handle: handle, launch: launch, cleared: variant != "unknown" && variant != "bare launch"})
	}
	if err = st.Close(); err != nil {
		t.Fatal(err)
	}
	var rt *upgradeOwnershipRuntime
	for restart := 0; restart < 2; restart++ {
		st, err = sqlite.OpenPreMigrated(dir)
		if err != nil {
			t.Fatal(err)
		}
		rt = &upgradeOwnershipRuntime{probes: map[string]int{}, hostChecks: map[string]int{}}
		m := sessionmanager.New(sessionmanager.Deps{Store: st, Runtime: rt})
		for range 2 {
			if err = m.PrepareTrackerIntake(ctx); err != nil {
				t.Fatal(err)
			}
		}
		for i, f := range fixtures {
			o, found, e := st.GetTrackerIntakeOwnership(ctx, f.rec.ID)
			if e != nil || !found || o.Pending {
				t.Fatalf("owner%d not retained failed: %+v %v", i, o, e)
			}
			if o.HoldsCapacity() == f.cleared {
				t.Errorf("restart%d owner%d hold=%t want=%t", restart, i, o.HoldsCapacity(), !f.cleared)
			}
			if i < 6 && restart == 0 && (rt.probes[f.handle+"/"+f.launch] == 0 || rt.hostChecks[f.handle] == 0) {
				t.Errorf("owner%d missing independent exact probe + host check: probes=%v hosts=%v", i, rt.probes, rt.hostChecks)
			}
			if i == 5 {
				for _, owner := range o.Owners() {
					if owner.Released {
						t.Error("retained host was released with agent slot")
					}
				}
			}
			if i < 5 {
				for _, owner := range o.Owners() {
					if !owner.Released {
						t.Errorf("restart%d owner%d completion was not durable: %+v", restart, i, owner)
					}
				}
			}
		}
		if err = st.Close(); err != nil {
			t.Fatal(err)
		}
	}
	st, err = sqlite.OpenPreMigrated(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	project, _, err := st.GetProject(ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	project.Config.TrackerIntake.Limits.MaxConcurrent = 3
	if err = st.UpsertProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	attempts := 0
	tracker := &fakeTracker{issues: []domain.Issue{{ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: "acme/demo#20"}, State: domain.IssueOpen, Assignees: []string{"alice"}}, {ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: "acme/demo#21"}, State: domain.IssueOpen, Assignees: []string{"alice"}}}}
	sp := ticketOwnershipSpawner(func(ctx context.Context, cfg ports.SpawnConfig) (domain.Session, int, int, error) {
		attempts++
		_, e := st.CreateTrackerIntakeSession(ctx, domain.SessionRecord{ProjectID: "demo", IssueID: cfg.IssueID, Kind: domain.KindWorker, Harness: domain.HarnessFake, CreatedAt: time.Now(), UpdatedAt: time.Now()}, *cfg.TrackerIntakeLimits)
		return domain.Session{}, 0, 0, e
	})
	observer := New(singleResolver(tracker), st, sp, Config{Logger: slog.New(slog.NewJSONHandler(&log, nil))})
	for range 2 {
		if err = observer.Poll(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if attempts != 1 {
		t.Errorf("upgrade must admit exactly spare slot, attempts=%d", attempts)
	}
	if _, err = st.CreateTrackerIntakeSession(ctx, domain.SessionRecord{ProjectID: "demo", IssueID: "github:acme/demo#22", CreatedAt: time.Now(), UpdatedAt: time.Now()}, domain.AutomatedSessionLimits{MaxConcurrent: 3, MaxStartsPerPass: 2}); !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
		t.Errorf("true limit: %v", err)
	}
	unknown := fixtures[6].rec
	foundEvent := false
	for _, line := range bytes.Split(log.Bytes(), []byte("\n")) {
		var e map[string]any
		if json.Unmarshal(line, &e) == nil && e["project"] == "demo" && e["ticket"] == string(unknown.IssueID) && e["sessionID"] == string(unknown.ID) {
			foundEvent = true
		}
	}
	if !foundEvent {
		t.Errorf("missing held unknown diagnostic: %s", log.String())
	}
}

func TestTicketReleaseOrderingStoppedChildKeepsCapacity(t *testing.T) {
	for _, variant := range []string{"saved prompt", "bare launch", "unnamed after completed"} {
		t.Run(variant, func(t *testing.T) {
			ctx := context.Background()
			st := sqlitetest.MustOpen(t)
			limit := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
			if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "demo", RepoOriginURL: "https://github.com/acme/demo.git", Config: domain.ProjectConfig{TrackerIntake: domain.TrackerIntakeConfig{Enabled: true, Assignee: "alice", Limits: limit}}}); err != nil {
				t.Fatal(err)
			}
			seed := domain.SessionRecord{ProjectID: "demo", IssueID: "github:acme/demo#1", Kind: domain.KindWorker, Harness: domain.HarnessFake, CreatedAt: time.Now(), UpdatedAt: time.Now(), Activity: domain.Activity{State: domain.ActivityExited}}
			if variant == "saved prompt" {
				seed.Metadata = domain.SessionMetadata{RuntimeHandleID: "h1", RuntimeLaunchID: "stopped-launch", WorkspacePath: "/ws/owner", Prompt: "continue"}
			}
			rec, err := st.CreateTrackerIntakeSession(ctx, seed, limit)
			if err != nil {
				t.Fatal(err)
			}
			r := domain.TrackerIntakeRecoveryReservation{CapacityReleased: true, ReleasedRuntimeLaunchID: "stopped-launch", CleanupConfirmed: true}
			if variant == "saved prompt" {
				r.RuntimeLaunchID = "stopped-launch"
				r.RuntimeHandleIDs = []string{"h1"}
			}
			if variant == "unnamed after completed" {
				r.ControllerPossible = true
				r.ReleasedRuntimeHandleIDs = []string{"old"}
				r.RuntimeTeardownCompletedLaunchID = "stopped-launch"
				r.RuntimeTeardownCompletedHandleIDs = []string{"old"}
			}
			if err = st.ReserveTrackerIntakeRecovery(ctx, rec.ID, r); err != nil {
				t.Fatal(err)
			}
			if variant != "saved prompt" {
				if err = st.FailTrackerIntakeSession(ctx, rec.ID, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			tr := &fakeTracker{issues: []domain.Issue{{ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: "acme/demo#2"}, State: domain.IssueOpen, Assignees: []string{"alice"}}}}
			sp := &fakeSpawner{}
			if err = New(singleResolver(tr), st, sp, Config{Logger: discardLogger()}).Poll(ctx); err != nil {
				t.Fatal(err)
			}
			if len(sp.calls) != 0 {
				t.Errorf("watcher credited ambiguous stopped owner: %d", len(sp.calls))
			}
			seed.IssueID = "github:acme/demo#2"
			if _, err = st.CreateTrackerIntakeSession(ctx, seed, limit); !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
				t.Errorf("transaction credited ambiguous stopped owner: %v", err)
			}
		})
	}
}
