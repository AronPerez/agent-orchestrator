package store_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestTicketOwnershipAdmissionMatrix(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, row := range []string{"missing", "terminated", "live"} {
			for _, generation := range []string{"matching", "unknown", "replacement"} {
				t.Run(state+"/"+row+"/"+generation, func(t *testing.T) {
					ctx := context.Background()
					dir := t.TempDir()
					st := sqlitetest.MustOpenAt(t, dir)
					seedProject(t, st, "demo")
					seed := sampleRecord("demo")
					seed.IssueID = "github:acme/demo#1"
					seed.Mode = domain.SessionModeTUI
					seed.Metadata = domain.SessionMetadata{RuntimeHandleID: "row-runtime", RuntimeLaunchID: "row-launch"}
					limits := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
					rec, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
					if err != nil {
						t.Fatal(err)
					}
					owner := domain.TrackerIntakeRecoveryReservation{RuntimeHandleIDs: []string{"row-runtime"}, RuntimeLaunchID: "row-launch", DeliveryPossible: true}
					if generation == "unknown" {
						owner.RuntimeLaunchID = ""
					}
					if generation == "replacement" {
						owner.RuntimeHandleIDs, owner.RuntimeLaunchID = []string{"reserved-runtime"}, "reserved-launch"
					}
					if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, owner); err != nil {
						t.Fatal(err)
					}
					switch row {
					case "missing":
						db, err := sql.Open("sqlite", filepath.Join(dir, "ao.db"))
						if err != nil {
							t.Fatal(err)
						}
						defer db.Close()
						if _, err := db.ExecContext(ctx, `DELETE FROM sessions WHERE id=?`, rec.ID); err != nil {
							t.Fatal(err)
						}
						if _, found, err := st.GetSession(ctx, rec.ID); err != nil || found {
							t.Fatalf("missing fixture: found=%t err=%v", found, err)
						}
					case "terminated":
						rec.IsTerminated = true
						if err := st.UpdateSession(ctx, rec); err != nil {
							t.Fatal(err)
						}
					}
					if state == "failed" {
						db, err := sql.Open("sqlite", filepath.Join(dir, "ao.db"))
						if err != nil {
							t.Fatal(err)
						}
						defer db.Close()
						if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET state='handled', recovery_state=json_set(recovery_state, '$.failed', 'interrupted') WHERE session_id=?`, rec.ID); err != nil {
							t.Fatal(err)
						}
					}
					seed.IssueID = "github:acme/demo#2"
					if _, err := st.CreateTrackerIntakeSession(ctx, seed, limits); !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
						t.Fatalf("unresolved owner admitted next ticket: %v", err)
					}
					seed.IssueID = "github:acme/demo#1"
					_, err = st.CreateTrackerIntakeSession(ctx, seed, limits)
					if !errors.Is(err, ports.ErrTrackerIntakeActive) && !errors.Is(err, ports.ErrTrackerIntakeHandled) {
						t.Fatalf("ticket replay allowed: %v", err)
					}
				})
			}
		}
	}
}

func TestTicketOwnershipReleaseWriteRejectsChangedReservation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st := sqlitetest.MustOpenAt(t, dir)
	seedProject(t, st, "demo")
	seed := sampleRecord("demo")
	seed.IssueID = "github:acme/demo#1"
	seed.Metadata = domain.SessionMetadata{RuntimeHandleID: "runtime", RuntimeLaunchID: "launch"}
	rec, err := st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, domain.TrackerIntakeRecoveryReservation{RuntimeLaunchID: "launch", RuntimeHandleIDs: []string{"runtime"}}); err != nil {
		t.Fatal(err)
	}
	if err := st.FailTrackerIntakeSession(ctx, rec.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	owner, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
	if err != nil || !found {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "ao.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(recovery_state,'$.runtimeLaunchId','replacement','$.opaque',json('{"keep":true}')) WHERE session_id=?`, rec.ID); err != nil {
		t.Fatal(err)
	}
	proof := owner.Recovery
	proof.CapacityReleased, proof.ReleasedRuntimeLaunchID, proof.ReleasedRuntimeHandleIDs = true, "launch", []string{"runtime"}
	if err := st.RecordFailedTrackerIntakeRelease(ctx, owner, proof); err == nil {
		t.Fatal("stale release overwrote replacement")
	}
	current, _, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Recovery.CapacityReleased || current.Recovery.RuntimeLaunchID != "replacement" {
		t.Fatal("stale release changed ownership")
	}
	var raw string
	if err := db.QueryRowContext(ctx, `SELECT recovery_state FROM tracker_intake_handled WHERE session_id=?`, rec.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatal(err)
	}
	if string(payload["opaque"]) != "{\"keep\":true}" {
		t.Fatal("stale release lost opaque data")
	}
}

func TestTicketOwnershipReleaseAndLedgerID(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, kind := range []string{"runtime", "controller", "empty"} {
			for _, row := range []string{"missing", "terminated", "live"} {
				t.Run(state+"/"+kind+"/"+row, func(t *testing.T) {
					ctx := context.Background()
					dir := t.TempDir()
					st := sqlitetest.MustOpenAt(t, dir)
					seedProject(t, st, "demo")
					seed := sampleRecord("demo")
					seed.IssueID, seed.Metadata = "github:acme/demo#1", domain.SessionMetadata{}
					limits := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
					rec, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
					if err != nil {
						t.Fatal(err)
					}
					owner := domain.TrackerIntakeRecoveryReservation{CapacityReleased: true}
					if kind == "runtime" {
						owner.CompletedOwners = []domain.TrackerIntakeStoppedOwner{{HandleID: "runtime", LaunchID: "launch"}}
						owner.RuntimeLaunchID, owner.ReleasedRuntimeLaunchID = "launch", "launch"
						owner.RuntimeHandleIDs, owner.ReleasedRuntimeHandleIDs = []string{"runtime"}, []string{"runtime"}
						rec.Metadata.RuntimeLaunchID, rec.Metadata.RuntimeHandleID = "launch", "runtime"
					}
					if kind == "controller" {
						owner.CompletedOwners = []domain.TrackerIntakeStoppedOwner{{Controller: "controller"}}
						owner.ControllerPossible, owner.ControllerGeneration, owner.ReleasedControllerGeneration = true, "controller", "controller"
						rec.Mode, rec.Metadata.ControllerGeneration = domain.SessionModeChat, "controller"
					}
					if row == "terminated" {
						rec.IsTerminated = true
					}
					if err := st.UpdateSession(ctx, rec); err != nil {
						t.Fatal(err)
					}
					if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, owner); err != nil {
						t.Fatal(err)
					}
					if row == "missing" {
						db, err := sql.Open("sqlite", filepath.Join(dir, "ao.db"))
						if err != nil {
							t.Fatal(err)
						}
						defer db.Close()
						if _, err := db.ExecContext(ctx, `DELETE FROM sessions WHERE id=?`, rec.ID); err != nil {
							t.Fatal(err)
						}
						if _, found, err := st.GetSession(ctx, rec.ID); err != nil || found {
							t.Fatalf("missing fixture: found=%t err=%v", found, err)
						}
					}
					if state == "failed" {
						db, err := sql.Open("sqlite", filepath.Join(dir, "ao.db"))
						if err != nil {
							t.Fatal(err)
						}
						defer db.Close()
						raw, err := json.Marshal(owner)
						if err != nil {
							t.Fatal(err)
						}
						if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET state='handled', recovery_state=json_set(?, '$.failed', 'interrupted') WHERE session_id=?`, string(raw), rec.ID); err != nil {
							t.Fatal(err)
						}
					}
					seed.IssueID, seed.CreatedAt = "github:acme/demo#2", time.Now()
					next, err := st.CreateTrackerIntakeSession(ctx, seed, limits)
					if err != nil {
						t.Fatalf("proved release retained capacity: %v", err)
					}
					if next.ID == rec.ID {
						t.Fatalf("ledger ID reused: %s", rec.ID)
					}
				})
			}
		}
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
			st := newTestStore(t)
			seedProject(t, st, "demo")
			limits := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
			seed := sampleRecord("demo")
			seed.IssueID = "github:acme/demo#1"
			seed.Mode = domain.SessionModeTUI
			seed.Activity.State = domain.ActivityExited
			seed.Metadata.RuntimeHandleID = "old-runtime"
			seed.Metadata.RuntimeLaunchID = tt.launch
			seed.Metadata.RuntimeReleasedLaunchID = tt.release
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
					err = st.FailTrackerIntakeSession(ctx, rec.ID, time.Now())
				} else {
					err = st.CommitTrackerIntakeSession(ctx, rec.ID, time.Now())
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			next := sampleRecord("demo")
			next.IssueID = "github:acme/demo#2"
			_, err = st.CreateTrackerIntakeSession(ctx, next, limits)
			if tt.wantFree && err != nil {
				t.Fatalf("matching stopped capacity not freed: %v", err)
			}
			if !tt.wantFree && !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
				t.Fatalf("unproven capacity admitted: %v", err)
			}
		})
	}
}

func TestFailedTrackerCapacityIncludesReservedGeneration(t *testing.T) {
	for _, release := range []string{"failed", "legacy", "failed legacy"} {
		for _, reserved := range []string{"", "old-launch", "new-launch", "new-controller"} {
			t.Run(release+"/"+reserved, func(t *testing.T) {
				ctx := context.Background()
				st := newTestStore(t)
				seedProject(t, st, "demo")
				seed := sampleRecord("demo")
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
				seed.IssueID = "github:acme/demo#next"
				_, err = st.CreateTrackerIntakeSession(ctx, seed, limits)
				if wantFree && err != nil {
					t.Fatalf("matching release refused: %v", err)
				}
				if !wantFree && !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
					t.Fatalf("unreleased reservation admitted: %v", err)
				}
			})
		}
	}
}
