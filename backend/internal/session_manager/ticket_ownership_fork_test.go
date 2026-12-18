package sessionmanager

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestTicketOwnershipActionsBeforeSideEffects(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, row := range []string{"missing", "terminated", "live"} {
			for _, generation := range []string{"matching", "unknown", "replacement"} {
				for _, action := range []string{"Restore", "Kill", "Rollback", "Cleanup", "Reap"} {
					t.Run(state+"/"+row+"/"+generation+"/"+action, func(t *testing.T) {
						ctx, cancel := context.WithCancel(context.Background())
						defer cancel()
						dir := t.TempDir()
						st := sqlitetest.MustOpenAt(t, dir)
						if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "mer", Path: "/repo", Config: testRoleAgents()}); err != nil {
							t.Fatal(err)
						}
						now := time.Now().UTC().Add(-time.Minute)
						seed := domain.SessionRecord{ProjectID: "mer", IssueID: "github:acme/mer#1", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, Activity: domain.Activity{State: domain.ActivityIdle}, CreatedAt: now, UpdatedAt: now, Metadata: domain.SessionMetadata{WorkspacePath: "/ws/owner", WorkspaceRepoPath: "/repo", Branch: "ao/owner", RuntimeHandleID: "row-runtime", RuntimeLaunchID: "row-launch"}}
						rec, err := st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1})
						if err != nil {
							t.Fatal(err)
						}
						owner := trackerIntakeRecoveryForWorkspace(workspaceInfo(rec))
						owner.RuntimeLaunchID, owner.RuntimeHandleIDs = "row-launch", []string{"row-runtime"}
						if generation == "unknown" {
							owner.RuntimeLaunchID = ""
						}
						if generation == "replacement" {
							owner.RuntimeLaunchID, owner.RuntimeHandleIDs = "reserved-launch", []string{"reserved-runtime"}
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
							if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET state='handled', recovery_state=json_set(recovery_state, '$.failed', 'interrupted') WHERE session_id=?`, rec.ID); err != nil {
								t.Fatal(err)
							}
						}
						before, found, err := st.GetSession(ctx, rec.ID)
						if err != nil {
							t.Fatal(err)
						}
						child := seed
						child.IssueID, child.ParentSessionID, child.Metadata, child.Kind = "", rec.ID, domain.SessionMetadata{}, domain.KindSubagent
						if found {
							child, err = st.CreateSession(ctx, child)
							if err != nil {
								t.Fatal(err)
							}
							child, _, err = st.GetSession(ctx, child.ID)
							if err != nil {
								t.Fatal(err)
							}
						} else {
							child.ID = ""
						}
						rt := &fakeRuntime{fencedResult: ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed}, aliveByHandle: map[string]bool{"row-runtime": true, "reserved-runtime": true}}
						ws := &fakeWorkspace{}
						m := New(Deps{Store: st, Runtime: rt, Workspace: ws, Agents: singleAgent{agent: &fakeAgent{}}, Messenger: &fakeMessenger{}, Lifecycle: lifecycle.New(st, nil), DataDir: dir, BackgroundContext: ctx})
						switch action {
						case "Restore":
							_, _ = m.RestoreWithMode(ctx, rec.ID)
						case "Kill":
							_, _ = m.Kill(ctx, rec.ID)
						case "Rollback":
							_, _, _ = m.RollbackSpawn(ctx, rec.ID)
						case "Cleanup":
							_, _ = m.Cleanup(ctx, "mer")
						case "Reap":
							_ = m.reconcileReap(ctx, rec)
						}
						after, afterFound, err := st.GetSession(ctx, rec.ID)
						if err != nil {
							t.Fatal(err)
						}
						if afterFound != found || !reflect.DeepEqual(before, after) {
							t.Errorf("uncertain owner mutated: exists=%t/%t terminated=%t/%t revision=%d/%d", found, afterFound, before.IsTerminated, after.IsTerminated, before.Revision, after.Revision)
						}
						childAfter, ok, err := st.GetSession(ctx, child.ID)
						if child.ID != "" && (err != nil || !ok || !reflect.DeepEqual(child, childAfter)) {
							t.Errorf("collateral subagent changed: found=%t terminated=%t err=%v", ok, childAfter.IsTerminated, err)
						}
						if rt.created != 0 || rt.destroyed != 0 || ws.destroyed != 0 || ws.createCount != 0 || len(ws.restoreConfigs) != 0 || ws.stashCalls != 0 {
							t.Errorf("side effects before proof: runtime=%d/%d workspace=%d/%d restores=%d", rt.created, rt.destroyed, ws.createCount, ws.destroyed, len(ws.restoreConfigs))
						}
					})
				}
			}
		}
	}
}

func ticketOwnershipFixture(t *testing.T, state, row, generation string) (*Manager, *sqlite.Store, *sql.DB, domain.SessionRecord, *fakeRuntime, *fakeWorkspace) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	dir := t.TempDir()
	st := sqlitetest.MustOpenAt(t, dir)
	if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "mer", Path: "/repo", Config: testRoleAgents()}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(-time.Minute)
	seed := domain.SessionRecord{ProjectID: "mer", IssueID: "github:acme/mer#1", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, Activity: domain.Activity{State: domain.ActivityIdle}, CreatedAt: now, UpdatedAt: now, Metadata: domain.SessionMetadata{WorkspacePath: "/ws/owner", WorkspaceRepoPath: "/repo", Branch: "ao/owner", RuntimeHandleID: "row-runtime", RuntimeLaunchID: "row-launch"}}
	rec, err := st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1})
	if err != nil {
		t.Fatal(err)
	}
	owner := trackerIntakeRecoveryForWorkspace(workspaceInfo(rec))
	owner.RuntimeLaunchID, owner.RuntimeHandleIDs = "row-launch", []string{"row-runtime"}
	if generation == "unknown" {
		owner.RuntimeLaunchID = ""
	}
	if generation == "replacement" {
		owner.RuntimeLaunchID, owner.RuntimeHandleIDs = "reserved-launch", []string{"reserved-runtime"}
	}
	if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, owner); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "ao.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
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
	rt := &fakeRuntime{fencedResult: ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed}}
	ws := &fakeWorkspace{}
	m := New(Deps{Store: st, Runtime: rt, Workspace: ws, Agents: fakeAgents{}, Messenger: &fakeMessenger{}, Lifecycle: lifecycle.New(st, nil), DataDir: dir, BackgroundContext: ctx})
	return m, st, db, rec, rt, ws
}

func TestTicketOwnershipStartupMatrixAndRepeat(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, row := range []string{"missing", "terminated", "live"} {
			for _, generation := range []string{"matching", "unknown", "replacement"} {
				t.Run(state+"/"+row+"/"+generation, func(t *testing.T) {
					m, st, db, rec, rt, ws := ticketOwnershipFixture(t, state, row, generation)
					ctx := context.Background()
					before, found, err := st.GetSession(ctx, rec.ID)
					if err != nil {
						t.Fatal(err)
					}
					var original string
					if err := db.QueryRowContext(ctx, `SELECT recovery_state FROM tracker_intake_handled WHERE session_id=?`, rec.ID).Scan(&original); err != nil {
						t.Fatal(err)
					}
					var first, at string
					for pass := 0; pass < 3; pass++ {
						if pass > 0 {
							m = New(Deps{Store: st, Runtime: rt, Workspace: ws, Agents: fakeAgents{}, Lifecycle: lifecycle.New(st, nil), BackgroundContext: m.backgroundContext})
						}
						if err := m.Reconcile(ctx); err != nil {
							t.Fatal(err)
						}
						var actual, recorded, claimState string
						if err := db.QueryRowContext(ctx, `SELECT state,recovery_state,recorded_at FROM tracker_intake_handled WHERE session_id=?`, rec.ID).Scan(&claimState, &actual, &recorded); err != nil {
							t.Fatal(err)
						}
						if claimState != "handled" {
							t.Fatal("interrupted ticket remains replayable")
						}
						if pass == 0 {
							first, at = actual, recorded
							var old, settled map[string]any
							if err := json.Unmarshal([]byte(original), &old); err != nil {
								t.Fatal(err)
							}
							if err := json.Unmarshal([]byte(actual), &settled); err != nil {
								t.Fatal(err)
							}
							delete(old, "failed")
							delete(settled, "failed")
							if !reflect.DeepEqual(old, settled) {
								t.Fatal("startup changed ownership facts")
							}
						} else if first != actual || at != recorded {
							t.Fatal("repeat restart rewrote settled claim")
						}
						after, ok, err := st.GetSession(ctx, rec.ID)
						if err != nil || found != ok || !reflect.DeepEqual(before, after) {
							t.Fatalf("restart changed owner: found=%t/%t err=%v", found, ok, err)
						}
					}
					if rt.created != 0 || rt.destroyed != 0 || ws.destroyed != 0 || len(ws.restoreConfigs) != 0 {
						t.Fatal("restart changed resources")
					}
				})
			}
		}
	}
}

func TestTicketOwnershipRevalidatesBeforeMutation(t *testing.T) {
	for _, action := range []string{"Kill", "Restore", "Rollback"} {
		t.Run(action, func(t *testing.T) {
			row := "live"
			if action == "Restore" {
				row = "terminated"
			}
			m, st, db, rec, rt, ws := ticketOwnershipFixture(t, "failed", row, "matching")
			before, _, err := st.GetSession(context.Background(), rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedAlive, Reason: ports.FencedReasonExactMatch}
			if action == "Restore" {
				rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}
			}
			changed := false
			rt.onFencedProbe = func(ports.FencedRuntimeRef, ports.FencedProbeResult) {
				if changed {
					return
				}
				changed = true
				if _, err := db.ExecContext(context.Background(), `UPDATE tracker_intake_handled SET recovery_state=json_set(recovery_state,'$.runtimeLaunchId','new-launch','$.runtimeHandleIds',json('["new-runtime"]')) WHERE session_id=?`, rec.ID); err != nil {
					t.Fatal(err)
				}
			}
			switch action {
			case "Kill":
				_, _ = m.Kill(context.Background(), rec.ID)
			case "Restore":
				_, _ = m.RestoreWithMode(context.Background(), rec.ID)
			case "Rollback":
				_, _, _ = m.RollbackSpawn(context.Background(), rec.ID)
			}
			after, ok, err := st.GetSession(context.Background(), rec.ID)
			if err != nil || !ok || !reflect.DeepEqual(before, after) {
				t.Error("stale proof changed owner")
			}
			if rt.created != 0 || rt.destroyed != 0 || ws.destroyed != 0 || len(ws.restoreConfigs) != 0 {
				t.Fatal("stale proof caused side effects")
			}
		})
	}
}

func TestTicketOwnershipKillFreesCapacityPreservingDirtyWorkspace(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		t.Run(state, func(t *testing.T) {
			m, st, db, rec, rt, ws := ticketOwnershipFixture(t, state, "live", "matching")
			if state == "failed" {
				if _, err := db.ExecContext(context.Background(), `UPDATE tracker_intake_handled SET recovery_state=json_set(recovery_state,'$.opaque',json('{"keep":[1,2]}')) WHERE session_id=?`, rec.ID); err != nil {
					t.Fatal(err)
				}
			}
			rt.fencedResult = ports.FencedProbeResult{}
			rt.aliveByHandle = map[string]bool{"row-runtime": true}
			ws.destroyErr = ports.ErrWorkspaceDirty
			if freed, err := m.Kill(context.Background(), rec.ID); err != nil || freed {
				t.Fatalf("Kill: freed=%t err=%v", freed, err)
			}
			if rt.destroyed != 1 || rt.aliveByHandle["row-runtime"] {
				t.Fatal("proved current owner was not stopped")
			}
			after, ok, err := st.GetSession(context.Background(), rec.ID)
			if err != nil || !ok || !after.IsTerminated || after.Metadata.WorkspacePath != rec.Metadata.WorkspacePath {
				t.Fatal("dirty workspace lost its owner")
			}
			var claimState, raw string
			if err := db.QueryRowContext(context.Background(), `SELECT state,recovery_state FROM tracker_intake_handled WHERE session_id=?`, rec.ID).Scan(&claimState, &raw); err != nil {
				t.Fatal(err)
			}
			if (state == "pending" && claimState != "pending") || (state == "failed" && claimState != "handled") {
				t.Fatal("Kill changed ticket disposition")
			}
			var release domain.TrackerIntakeRecoveryReservation
			if err := json.Unmarshal([]byte(raw), &release); err != nil {
				t.Fatal(err)
			}
			if !release.CapacityReleased || release.ReleasedRuntimeLaunchID != rec.Metadata.RuntimeLaunchID || !reflect.DeepEqual(release.ReleasedRuntimeHandleIDs, []string{rec.Metadata.RuntimeHandleID}) {
				t.Fatal("Kill did not record exact stopped owner")
			}
			if state == "failed" {
				var payload map[string]json.RawMessage
				if err := json.Unmarshal([]byte(raw), &payload); err != nil {
					t.Fatal(err)
				}
				if string(payload["opaque"]) != "{\"keep\":[1,2]}" {
					t.Fatal("release lost opaque JSON")
				}
			}
			seed := rec
			seed.IssueID = "github:acme/mer#2"
			seed.IsTerminated = false
			seed.Metadata = domain.SessionMetadata{}
			if _, err := st.CreateTrackerIntakeSession(context.Background(), seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}); err != nil {
				t.Fatalf("stopped owner retained capacity: %v (%s)", err, raw)
			}
			ws.destroyErr = nil
			if _, err := m.Cleanup(context.Background(), "mer"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTicketOwnershipRestoreProvedStoppedOwner(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		t.Run(state, func(t *testing.T) {
			m, st, _, rec, rt, ws := ticketOwnershipFixture(t, state, "terminated", "matching")
			rec.Activity.State = domain.ActivityExited
			rec.Metadata.RuntimeReleasedLaunchID = rec.Metadata.RuntimeLaunchID
			rec.Metadata.AgentSessionID = "native-session"
			rec.Metadata.AgentSessionIDLaunchID = rec.Metadata.RuntimeLaunchID
			if err := st.UpdateSession(context.Background(), rec); err != nil {
				t.Fatal(err)
			}
			rt.fencedResult = ports.FencedProbeResult{}
			m.agents = singleAgent{agent: launchArgvAgent{argv: []string{"resume", "native-session"}}}
			m.lookPath = func(string) (string, error) { return "/bin/true", nil }
			m.executable = func() (string, error) { return "/opt/ao", nil }
			if _, err := m.RestoreWithMode(context.Background(), rec.ID); err != nil {
				t.Fatal(err)
			}
			if rt.created != 1 || len(ws.restoreConfigs) != 1 {
				t.Fatal("proved stopped owner did not restore")
			}
			if len(rt.inputs) != 0 {
				t.Fatal("restore replayed ticket prompt")
			}
		})
	}
}

func TestTicketOwnershipEmptySeedRollbackControl(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		t.Run(state, func(t *testing.T) {
			m, st, db, rec, rt, ws := ticketOwnershipFixture(t, state, "live", "matching")
			if _, err := db.ExecContext(context.Background(), `UPDATE tracker_intake_handled SET recovery_state=json_set('{}','$.failed',?) WHERE session_id=?`, map[string]string{"pending": "", "failed": "interrupted"}[state], rec.ID); err != nil {
				t.Fatal(err)
			}
			rec.Metadata = domain.SessionMetadata{}
			if err := st.UpdateSession(context.Background(), rec); err != nil {
				t.Fatal(err)
			}
			deleted, killed, err := m.RollbackSpawn(context.Background(), rec.ID)
			if err != nil || !deleted || killed {
				t.Fatalf("empty rollback: deleted=%t killed=%t err=%v", deleted, killed, err)
			}
			if rt.created != 0 || rt.destroyed != 0 || ws.destroyed != 0 {
				t.Fatal("empty seed touched resources")
			}
		})
	}
}

func TestTicketOwnershipRollbackWorkspaceRequiresProof(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		t.Run(state, func(t *testing.T) {
			m, _, _, rec, rt, ws := ticketOwnershipFixture(t, state, "live", "matching")
			if m.destroySpawnWorkspace(context.Background(), workspaceInfo(rec), nil) {
				t.Error("rollback removed workspace with an unknown owner")
			}
			if rt.destroyed != 0 || ws.destroyed != 0 {
				t.Fatal("rollback bypassed ownership proof")
			}
		})
	}
}

func TestTicketOwnershipCleanupBindsActualWorkspace(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		t.Run(state, func(t *testing.T) {
			m, _, _, rec, rt, ws := ticketOwnershipFixture(t, state, "terminated", "matching")
			rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}
			target := workspaceInfo(rec)
			target.Path = "/ws/another-owner"
			_, refusal := m.cleanupOneWithPlan(context.Background(), rec, target, nil, false)
			if !refusal.refused() || ws.destroyed != 0 {
				t.Fatal("cleanup modified a workspace outside the proved owner")
			}
		})
	}
}

func TestTicketOwnershipCleanupPreservesRestoredManualRow(t *testing.T) {
	ctx := context.Background()
	st := sqlitetest.MustOpen(t)
	if err := st.UpsertProject(ctx, domain.ProjectRecord{ID: "mer", Config: testRoleAgents()}); err != nil {
		t.Fatal(err)
	}
	rec, err := st.CreateSession(ctx, domain.SessionRecord{ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, Activity: domain.Activity{State: domain.ActivityIdle}, CreatedAt: time.Now(), UpdatedAt: time.Now(), Metadata: domain.SessionMetadata{WorkspacePath: "/ws/manual", Branch: "ao/manual", RuntimeHandleID: "current-runtime", RuntimeLaunchID: "current-launch"}})
	if err != nil {
		t.Fatal(err)
	}
	ws := &fakeWorkspace{}
	m := New(Deps{Store: st, Workspace: ws, Runtime: &fakeRuntime{}, Agents: fakeAgents{}, Lifecycle: lifecycle.New(st, nil)})
	stale := rec
	stale.IsTerminated = true
	_, refusal := m.cleanupOneWithPlan(ctx, stale, workspaceInfo(stale), nil, false)
	if !refusal.refused() || ws.destroyed != 0 {
		t.Fatal("ticket workspace fencing weakened the restored manual-row guard")
	}
}

func TestTicketOwnershipRollbackStopsCurrentChatBeforeSeedDeletion(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		t.Run(state, func(t *testing.T) {
			m, _, db, rec, _, _ := ticketOwnershipFixture(t, state, "live", "matching")
			ctx := context.Background()
			if _, err := db.ExecContext(ctx, `UPDATE sessions SET session_mode='chat',workspace_path='',workspace_repo_path='',branch='',runtime_handle_id='',runtime_launch_id='',controller_generation='current-controller' WHERE id=?`, rec.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(json_remove(recovery_state,'$.runtimeLaunchId','$.runtimeHandleIds','$.workspacePath','$.workspaceRepoPath','$.branch'),'$.controllerPossible',json('true'),'$.controllerGeneration','current-controller') WHERE session_id=?`, rec.ID); err != nil {
				t.Fatal(err)
			}
			launcher := &recordingLauncher{}
			m.chat = launcher
			deleted, _, err := m.RollbackSpawn(ctx, rec.ID)
			if err != nil || deleted || len(launcher.stopped) != 1 {
				t.Fatalf("rollback lost controller before stopping: deleted=%t stops=%v err=%v", deleted, launcher.stopped, err)
			}
		})
	}
}

func TestTicketOwnershipRuntimeRollbackChecksTarget(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		t.Run(state, func(t *testing.T) {
			m, _, _, rec, rt, _ := ticketOwnershipFixture(t, state, "live", "matching")
			rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedAlive, Reason: ports.FencedReasonExactMatch}
			if m.destroySpawnRuntimeAfterFailure(context.Background(), rec.ID, ports.RuntimeHandle{ID: "another-runtime"}) {
				t.Error("rollback accepted an unreserved target")
			}
			if rt.destroyed != 0 {
				t.Fatal("rollback destroyed another runtime")
			}
		})
	}
}

func TestTicketOwnershipKillProvedUnpublishedOwner(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		t.Run(state, func(t *testing.T) {
			m, st, _, rec, rt, ws := ticketOwnershipFixture(t, state, "live", "matching")
			rec.Metadata = domain.SessionMetadata{}
			if err := st.UpdateSession(context.Background(), rec); err != nil {
				t.Fatal(err)
			}
			rt.fencedResult = ports.FencedProbeResult{}
			rt.aliveByHandle = map[string]bool{"row-runtime": true}
			if state == "failed" {
				before, _, e := st.GetSession(context.Background(), rec.ID)
				if e != nil {
					t.Fatal(e)
				}
				if _, e = m.Kill(context.Background(), rec.ID); e == nil {
					t.Fatal("failed reservation without a published row owner allowed Kill")
				}
				after, found, e := st.GetSession(context.Background(), rec.ID)
				if e != nil || !found || !reflect.DeepEqual(before, after) || rt.destroyed != 0 || ws.destroyed != 0 {
					t.Fatal("unpublished failed owner had side effects")
				}
				return
			}
			if _, err := m.Kill(context.Background(), rec.ID); err != nil {
				t.Fatal(err)
			}
			if rt.destroyed != 1 || ws.destroyed != 1 {
				t.Fatalf("proved unpublished owner not cleaned: runtime=%d workspace=%d", rt.destroyed, ws.destroyed)
			}
			seed := rec
			seed.IssueID = "github:acme/mer#2"
			if _, err := st.CreateTrackerIntakeSession(context.Background(), seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}); err != nil {
				t.Fatalf("proved stopped owner retained slot: %v", err)
			}
		})
	}
}

func TestTicketOwnershipWorkspaceOnlyStartPreservesSeed(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		t.Run(state, func(t *testing.T) {
			m, st, db, rec, rt, ws := ticketOwnershipFixture(t, state, "live", "matching")
			if _, err := db.ExecContext(context.Background(), `UPDATE tracker_intake_handled SET recovery_state=json_remove(recovery_state,'$.runtimeLaunchId','$.runtimeHandleIds') WHERE session_id=?`, rec.ID); err != nil {
				t.Fatal(err)
			}
			rec.Metadata = domain.SessionMetadata{}
			if err := st.UpdateSession(context.Background(), rec); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := m.Reconcile(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			if _, ok, err := st.GetSession(context.Background(), rec.ID); err != nil || !ok {
				t.Fatal("workspace owner seed was removed")
			}
			seed := rec
			seed.IssueID = "github:acme/mer#2"
			if _, err := st.CreateTrackerIntakeSession(context.Background(), seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}); err != nil {
				t.Fatal("workspace-only failed start retained runtime capacity")
			}
			if rt.created != 0 || rt.destroyed != 0 || ws.destroyed != 0 {
				t.Fatal("startup changed resources")
			}
		})
	}
}

func TestTicketOwnershipChatGenerationMatrix(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, row := range []string{"missing", "terminated", "live"} {
			for _, generation := range []string{"matching", "unknown", "replacement"} {
				t.Run(state+"/"+row+"/"+generation, func(t *testing.T) {
					m, st, db, rec, rt, ws := ticketOwnershipFixture(t, state, row, "matching")
					if row != "missing" {
						rec.Mode = domain.SessionModeChat
						rec.Metadata.RuntimeHandleID, rec.Metadata.RuntimeLaunchID = "", ""
						rec.Metadata.ControllerGeneration = "row-controller"
						if err := st.UpdateSession(context.Background(), rec); err != nil {
							t.Fatal(err)
						}
					}
					if row != "missing" {
						if _, err := db.ExecContext(context.Background(), `UPDATE sessions SET session_mode='chat',runtime_handle_id='',runtime_launch_id='',controller_generation='row-controller' WHERE id=?`, rec.ID); err != nil {
							t.Fatal(err)
						}
					}
					controller := "row-controller"
					if generation == "unknown" {
						controller = ""
					}
					if generation == "replacement" {
						controller = "reserved-controller"
					}
					if _, err := db.ExecContext(context.Background(), `UPDATE tracker_intake_handled SET recovery_state=json_set(json_remove(recovery_state,'$.runtimeLaunchId','$.runtimeHandleIds'),'$.controllerPossible',json('true'),'$.controllerGeneration',?) WHERE session_id=?`, controller, rec.ID); err != nil {
						t.Fatal(err)
					}
					launcher := &recordingLauncher{}
					m.chat = launcher
					before, found, err := st.GetSession(context.Background(), rec.ID)
					if err != nil {
						t.Fatal(err)
					}
					_, killErr := m.Kill(context.Background(), rec.ID)
					allowed := generation == "matching" && row != "missing"
					if allowed {
						if killErr != nil || len(launcher.stopped) != 1 {
							t.Fatalf("proved Chat owner refused: %v stops=%v", killErr, launcher.stopped)
						}
					} else {
						after, ok, err := st.GetSession(context.Background(), rec.ID)
						if err != nil || ok != found || !reflect.DeepEqual(before, after) {
							t.Fatal("unproved Chat owner changed row")
						}
						if len(launcher.stopped) != 0 || len(launcher.started) != 0 || len(launcher.turns) != 0 || rt.destroyed != 0 || ws.destroyed != 0 {
							t.Fatal("unproved Chat generation caused side effects")
						}
					}
				})
			}
		}
	}
}

func TestTicketOwnershipChatOlderReleaseCannotAuthorizeReplacement(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		t.Run(state, func(t *testing.T) {
			m, _, db, rec, _, ws := ticketOwnershipFixture(t, state, "live", "matching")
			ctx := context.Background()
			if _, err := db.ExecContext(ctx, `UPDATE sessions SET session_mode='chat',runtime_handle_id='',runtime_launch_id='',controller_generation='older-controller' WHERE id=?`, rec.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(json_remove(recovery_state,'$.runtimeLaunchId','$.runtimeHandleIds'),'$.controllerPossible',json('true'),'$.controllerGeneration','replacement-controller','$.capacityReleased',json('true'),'$.releasedControllerGeneration','older-controller') WHERE session_id=?`, rec.ID); err != nil {
				t.Fatal(err)
			}
			launcher := &recordingLauncher{}
			m.chat = launcher
			_, _ = m.Kill(ctx, rec.ID)
			if len(launcher.stopped) != 0 || len(launcher.started) != 0 || ws.destroyed != 0 {
				t.Fatal("older release authorized a replacement Chat owner")
			}
		})
	}
}

func TestTicketOwnershipKillChecksBeforeProvisionCancellation(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		t.Run(state, func(t *testing.T) {
			m, st, _, rec, _, _ := ticketOwnershipFixture(t, state, "live", "unknown")
			if _, err := m.setProvisionState(context.Background(), rec.ID, domain.SessionProvisionProvisioning, ""); err != nil {
				t.Fatal(err)
			}
			cancelled := false
			done := make(chan struct{})
			close(done)
			m.asyncChatSpawns[rec.ID] = &asyncChatSpawnRun{cancel: func() { cancelled = true }, done: done}
			_, _ = m.Kill(context.Background(), rec.ID)
			after, _, err := st.GetSession(context.Background(), rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			if cancelled || after.ProvisionState != domain.SessionProvisionProvisioning {
				t.Fatal("Kill cancelled provisioning before owner proof")
			}
		})
	}
}

func TestTicketOwnershipReleasedWorkspaceRemainsReserved(t *testing.T) {
	m, st, db, rec, _, ws := ticketOwnershipFixture(t, "failed", "terminated", "matching")
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(recovery_state,'$.capacityReleased',json('true'),'$.releasedRuntimeLaunchId','row-launch','$.releasedRuntimeHandleIds',json('["row-runtime"]')) WHERE session_id=?`, rec.ID); err != nil {
		t.Fatal(err)
	}
	seed := rec
	seed.IssueID = "github:acme/mer#2"
	seed.IsTerminated = false
	seed.Metadata = domain.SessionMetadata{}
	other, err := st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 3, MaxStartsPerPass: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ReserveTrackerIntakeRecovery(ctx, other.ID, domain.TrackerIntakeRecoveryReservation{WorkspacePath: rec.Metadata.WorkspacePath, CapacityReleased: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM sessions WHERE id=?`, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Cleanup(ctx, "mer"); err != nil {
		t.Fatal(err)
	}
	if ws.destroyed != 0 {
		t.Fatal("capacity release removed another reservation's workspace")
	}
	if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(recovery_state,'$.cleanupConfirmed',json('true')) WHERE session_id=?`, other.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Cleanup(ctx, "mer"); err != nil {
		t.Fatal(err)
	}
	if ws.destroyed != 1 {
		t.Fatal("conclusively unshared workspace did not clean up")
	}
}

func TestTicketOwnershipFinishedCleanupReleasesWorkspaceFence(t *testing.T) {
	m, st, db, rec, _, ws := ticketOwnershipFixture(t, "failed", "terminated", "matching")
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(recovery_state,'$.capacityReleased',json('true'),'$.releasedRuntimeLaunchId','row-launch','$.releasedRuntimeHandleIds',json('["row-runtime"]')) WHERE session_id=?`, rec.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Cleanup(ctx, "mer"); err != nil {
		t.Fatal(err)
	}
	owner, failed, err := st.GetFailedTrackerIntakeRecovery(ctx, rec.ID)
	if err != nil || !failed || !owner.CleanupConfirmed {
		t.Fatal("finished cleanup retained workspace fence")
	}
	if _, err := m.Cleanup(ctx, "mer"); err != nil {
		t.Fatal(err)
	}
	if ws.destroyed != 1 {
		t.Fatal("repeat cleanup revisited released workspace")
	}
}

func TestTicketOwnershipStoppedTerminatedReapReleasesCapacity(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, host := range []string{"absent", "exited host"} {
			t.Run(state+"/"+host, func(t *testing.T) {
				m, st, _, rec, rt, ws := ticketOwnershipFixture(t, state, "terminated", "matching")
				rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}
				if host == "exited host" {
					rt.fencedResult.Reason = ports.FencedReasonExactExited
					rt.aliveByHandle = map[string]bool{"row-runtime": true}
				}
				ws.destroyErr = ports.ErrWorkspaceDirty
				if host == "exited host" {
					if err := m.Reconcile(context.Background()); err != nil {
						t.Fatal(err)
					}
					held, _, e := st.GetTrackerIntakeOwnership(context.Background(), rec.ID)
					if e != nil || !held.HoldsCapacity() || rt.destroyed != 0 {
						t.Fatal("exit proof cleared a still-present supervisor")
					}
					rt.aliveByHandle["row-runtime"] = false
				}
				if err := m.Reconcile(context.Background()); err != nil {
					t.Fatal(err)
				}
				seed := rec
				seed.IsTerminated = false
				seed.IssueID = "github:acme/mer#2"
				seed.Metadata = domain.SessionMetadata{}
				if _, err := st.CreateTrackerIntakeSession(context.Background(), seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}); err != nil {
					t.Fatalf("proved stopped terminated owner retained capacity: %v", err)
				}
				owner, failed, err := st.GetFailedTrackerIntakeRecovery(context.Background(), rec.ID)
				if err != nil || !failed || !owner.CapacityReleased || owner.CleanupConfirmed {
					t.Fatalf("release lost workspace fence: %+v failed=%t err=%v", owner, failed, err)
				}
				if ws.destroyed != 0 {
					t.Fatal("reap removed workspace")
				}
				if rt.destroyed != 0 {
					t.Fatal("absence proof stopped an unrelated supervisor")
				}
			})
		}
	}
}

func TestTicketOwnershipIncompleteStoppedOwnerReleasesCapacity(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		t.Run(state, func(t *testing.T) {
			m, st, db, rec, rt, ws := ticketOwnershipFixture(t, state, "live", "matching")
			if _, err := db.ExecContext(context.Background(), `UPDATE sessions SET workspace_path='',workspace_repo_path='',branch='' WHERE id=?`, rec.ID); err != nil {
				t.Fatal(err)
			}
			rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}
			if err := m.Reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}
			if _, ok, err := st.GetSession(context.Background(), rec.ID); err != nil || !ok {
				t.Fatal("workspace reservation lost its row")
			}
			seed := rec
			seed.Metadata = domain.SessionMetadata{}
			seed.IssueID = "github:acme/mer#2"
			if _, err := st.CreateTrackerIntakeSession(context.Background(), seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}); err != nil {
				t.Fatalf("proved stopped owner retained capacity: %v", err)
			}
			if ws.destroyed != 0 {
				t.Fatal("runtime proof removed ambiguous workspace")
			}
		})
	}
}

func TestTicketOwnershipFreshProbeRequiresAbsentHandle(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, probe := range []struct {
			name   string
			result ports.FencedProbeResult
			alive  bool
			free   bool
		}{
			{"exact absence", ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}, false, true},
			{"exact exit", ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactExited}, false, true},
			{"backend absence", ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonBackendAbsent}, false, true},
			{"unknown", ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed}, false, false},
			{"replacement", ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonGenerationMismatch}, true, false},
			{"absence with live handle", ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}, true, false},
			{"exit with live handle", ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactExited}, true, false},
		} {
			t.Run(state+"/"+probe.name, func(t *testing.T) {
				m, st, _, rec, rt, ws := ticketOwnershipFixture(t, state, "terminated", "matching")
				rt.fencedResult = probe.result
				rt.aliveByHandle = map[string]bool{"row-runtime": probe.alive}
				ctx := context.Background()
				if err := m.Reconcile(ctx); err != nil {
					t.Fatal(err)
				}
				owner, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
				if err != nil || !found {
					t.Fatal(err)
				}
				if owner.Recovery.CapacityReleased != probe.free {
					t.Errorf("persisted release=%t free=%t", owner.Recovery.CapacityReleased, probe.free)
				}
				seed := rec
				seed.IsTerminated = false
				seed.Metadata = domain.SessionMetadata{}
				seed.IssueID = "github:acme/mer#2"
				_, err = st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1})
				if (probe.free && err != nil) || (!probe.free && !errors.Is(err, ports.ErrAutomatedSessionCapacity)) {
					t.Errorf("admission free=%t: %v", probe.free, err)
				}
				if rt.destroyed != 0 || rt.created != 0 || ws.destroyed != 0 {
					t.Fatal("fresh probe without absent handle caused collateral effects")
				}
			})
		}
	}
}

func TestTicketOwnershipStoppedReplacementChatClearsOnlyItsGeneration(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		t.Run(state, func(t *testing.T) {
			m, st, db, rec, _, _ := ticketOwnershipFixture(t, state, "live", "matching")
			ctx := context.Background()
			if _, err := db.ExecContext(ctx, `UPDATE sessions SET session_mode='chat',runtime_handle_id='',runtime_launch_id='',controller_generation='new-controller' WHERE id=?`, rec.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(json_remove(recovery_state,'$.runtimeLaunchId','$.runtimeHandleIds'),'$.deliveryPossible',json('true'),'$.controllerPossible',json('true'),'$.controllerGeneration','old-controller','$.capacityReleased',json('true'),'$.releasedControllerGeneration','old-controller') WHERE session_id=?`, rec.ID); err != nil {
				t.Fatal(err)
			}
			launcher := &recordingLauncher{}
			m.chat = launcher
			if _, err := m.Kill(ctx, rec.ID); err != nil {
				t.Fatalf("independently released older controller blocked exact current stop: %v", err)
			}
			if len(launcher.stopped) != 1 {
				t.Fatalf("targeted controller stops=%v", launcher.stopped)
			}
			if err := New(Deps{Store: st, Runtime: &fakeRuntime{}, Workspace: &fakeWorkspace{}}).PrepareTrackerIntake(ctx); err != nil {
				t.Fatal(err)
			}
			o, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
			if err != nil || !found || o.HoldsCapacity() || o.Recovery.ReleasedControllerGeneration != "new-controller" {
				t.Fatalf("matching stopped replacement stranded capacity: %+v %v", o, err)
			}
		})
	}
}

func TestTicketOwnershipKillProtectsOccupiedHandleOnDeadEvidence(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, reason := range []ports.FencedProbeReason{ports.FencedReasonExactAbsent, ports.FencedReasonExactExited, ports.FencedReasonBackendAbsent} {
			t.Run(state+"/"+string(reason), func(t *testing.T) {
				m, st, _, rec, rt, ws := ticketOwnershipFixture(t, state, "live", "matching")
				ctx := context.Background()
				rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: reason}
				rt.aliveByHandle = map[string]bool{"row-runtime": true}
				before, _, err := st.GetSession(ctx, rec.ID)
				if err != nil {
					t.Fatal(err)
				}
				_, killErr := m.Kill(ctx, rec.ID)
				after, found, err := st.GetSession(ctx, rec.ID)
				if killErr == nil || err != nil || !found || !reflect.DeepEqual(before, after) || rt.destroyed != 0 || ws.destroyed != 0 {
					t.Fatalf("dead-generation evidence authorized occupied handle: err=%v runtime=%d workspace=%d", killErr, rt.destroyed, ws.destroyed)
				}
			})
		}
	}
}

func TestTicketOwnershipReapTargetsOnlyProvedCurrentLeak(t *testing.T) {
	for _, proof := range []string{"absent reservation", "unknown reservation"} {
		t.Run(proof, func(t *testing.T) {
			m, st, db, rec, rt, ws := ticketOwnershipFixture(t, "failed", "terminated", "matching")
			ctx := context.Background()
			if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(recovery_state,'$.runtimeLaunchId','other-launch','$.runtimeHandleIds',json('["other-runtime"]')) WHERE session_id=?`, rec.ID); err != nil {
				t.Fatal(err)
			}
			rt.aliveByHandle = map[string]bool{"row-runtime": true, "other-runtime": false}
			rt.fencedResults = map[string]ports.FencedProbeResult{"row-runtime": {Liveness: ports.FencedAlive, Reason: ports.FencedReasonExactMatch}, "other-runtime": {Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}}
			if proof == "unknown reservation" {
				rt.fencedResults["other-runtime"] = ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed}
			}
			if err := m.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			want := 0
			if proof == "absent reservation" {
				want = 1
			}
			if rt.destroyed != want || ws.destroyed != 0 {
				t.Fatalf("targeted leak cleanup runtimes=%d want%d workspaces=%d", rt.destroyed, want, ws.destroyed)
			}
			owner, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
			if err != nil || !found || !owner.HoldsCapacity() {
				t.Fatal("capacity freed before fresh stop proof")
			}
			if proof == "absent reservation" {
				rt.fencedResults["row-runtime"] = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}
				if err := m.Reconcile(ctx); err != nil {
					t.Fatal(err)
				}
				owner, found, err = st.GetTrackerIntakeOwnership(ctx, rec.ID)
				if err != nil || !found || owner.HoldsCapacity() || !owner.Recovery.CapacityReleased {
					t.Fatal("fresh proof for every owner failed to free capacity")
				}
			}
		})
	}
}

func TestTicketOwnershipUnpublishedPendingRetainedHostKill(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, stopFailure := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stopFailure%t", state, stopFailure), func(t *testing.T) {
				m, st, db, rec, rt, ws := ticketOwnershipFixture(t, state, "live", "matching")
				ctx := context.Background()
				if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(recovery_state,'$.deliveryPossible',json('true')) WHERE session_id=?`, rec.ID); err != nil {
					t.Fatal(err)
				}
				rec.Metadata = domain.SessionMetadata{}
				if err := st.UpdateSession(ctx, rec); err != nil {
					t.Fatal(err)
				}
				rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}
				rt.aliveByHandle = map[string]bool{"row-runtime": true}
				if stopFailure {
					rt.destroyErr = errors.New("retained host did not stop")
				}
				_, killErr := m.Kill(ctx, rec.ID)
				owner, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
				if err != nil || !found {
					t.Fatal(err)
				}
				if state == "pending" && !stopFailure {
					if killErr != nil || rt.destroyed != 1 || ws.destroyed != 1 || owner.HoldsCapacity() {
						t.Fatalf("sole unpublished reservation not cleaned after stop: %v runtimes=%d workspaces=%d", killErr, rt.destroyed, ws.destroyed)
					}
				} else {
					if killErr == nil || ws.destroyed != 0 || owner.Recovery.CapacityReleased {
						t.Fatalf("unproved stop affected workspace or capacity: %v", killErr)
					}
					if state == "failed" && rt.destroyed != 0 {
						t.Fatal("failed unpublished owner stopped a possible replacement")
					}
				}
			})
		}
	}
}

func TestTicketOwnershipCleanupRetainsCreationPlan(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, kind := range []string{"occupied intent", "recovered child", "published", "published dirty"} {
			t.Run(state+"/"+kind, func(t *testing.T) {
				published := kind == "published" || kind == "published dirty"
				ctx := context.Background()
				dir := t.TempDir()
				root := filepath.Join(dir, "worktrees", "occupied")
				child := filepath.Join(root, "services", "api")
				if err := os.MkdirAll(child, 0o750); err != nil {
					t.Fatal(err)
				}
				sentinel := filepath.Join(root, "unrelated-owner")
				if err := os.WriteFile(sentinel, []byte("keep"), 0o600); err != nil {
					t.Fatal(err)
				}
				st := sqlitetest.MustOpenAt(t, filepath.Join(dir, "data"))
				project := domain.ProjectRecord{ID: "mer", Path: filepath.Join(dir, "canonical"), Config: testRoleAgents()}
				project.Config.PreRemove = []string{"printf harmless > cleanup-marker"}
				if kind == "recovered child" {
					project.Kind = domain.ProjectKindWorkspace
					if err := st.UpsertWorkspaceProject(ctx, project, []domain.WorkspaceRepoRecord{{Name: "api", RelativePath: "services/api"}}); err != nil {
						t.Fatal(err)
					}
				} else if err := st.UpsertProject(ctx, project); err != nil {
					t.Fatal(err)
				}
				seed := domain.SessionRecord{ProjectID: "mer", IssueID: "github:acme/mer#cleanup", Kind: domain.KindWorker, Harness: domain.HarnessFake, Mode: domain.SessionModeTUI, Activity: domain.Activity{State: domain.ActivityExited}, IsTerminated: true, CreatedAt: time.Now(), UpdatedAt: time.Now()}
				if published {
					seed.Metadata = domain.SessionMetadata{WorkspacePath: root, WorkspaceRepoPath: project.Path, Branch: "ao/cleanup"}
				}
				rec, err := st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1})
				if err != nil {
					t.Fatal(err)
				}
				if kind == "recovered child" {
					if err = st.UpsertSessionWorktree(ctx, domain.SessionWorktreeRecord{SessionID: rec.ID, RepoName: domain.RootWorkspaceRepoName, WorktreePath: root, Branch: "ao/cleanup", BaseSHA: "root-base", State: "active"}); err != nil {
						t.Fatal(err)
					}
				}
				owner := domain.TrackerIntakeRecoveryReservation{WorkspacePath: root, WorkspaceRepoPath: project.Path, Branch: "ao/cleanup", WorkspaceCreationIntent: !published, CapacityReleased: true}
				if err = st.ReserveTrackerIntakeRecovery(ctx, rec.ID, owner); err != nil {
					t.Fatal(err)
				}
				if state == "failed" {
					if err = st.FailTrackerIntakeSession(ctx, rec.ID, time.Now()); err != nil {
						t.Fatal(err)
					}
				}
				ws := &fakeWorkspace{}
				var targets []ports.WorkspaceInfo
				ws.destroyInfoHook = func(info ports.WorkspaceInfo) {
					targets = append(targets, info)
					if kind != "published" {
						ws.destroyErr = ports.ErrWorkspaceDirty
					}
				}
				m := New(Deps{Store: st, Runtime: &fakeRuntime{}, Workspace: ws, Agents: fakeAgents{}, Lifecycle: lifecycle.New(st, nil), DataDir: dir, BackgroundContext: ctx})
				if err = m.PrepareTrackerIntake(ctx); err != nil {
					t.Fatal(err)
				}
				for attempt := range 2 {
					result, e := m.Cleanup(ctx, "mer")
					if e != nil {
						t.Fatal(e)
					}
					if kind == "published" {
						if attempt == 0 && len(result.Cleaned) != 1 {
							t.Fatalf("published cleanup refused: %+v", result)
						}
					} else {
						if len(result.Skipped) != 1 || len(targets) != attempt+1 {
							t.Errorf("ambiguous cleanup did not preserve retry: %+v targets=%v", result, targets)
						}
						if len(targets) > 0 {
							last := targets[len(targets)-1]
							path := root
							if kind == "recovered child" {
								path = child
							}
							if last.Path != path || (!published && last.BaseSHA != trackerIntakeWorkspaceCreationFence) || (published && last.BaseSHA == trackerIntakeWorkspaceCreationFence) {
								t.Errorf("lost creation-intent fence or inventory: target=%+v wantPath=%s", last, path)
							}
						}
					}
					_, hookErr := os.Stat(filepath.Join(root, "cleanup-marker"))
					if (published && hookErr != nil) || (!published && !errors.Is(hookErr, os.ErrNotExist)) {
						t.Errorf("cleanup hook on unproved workspace: %v", hookErr)
					}
					data, e := os.ReadFile(sentinel)
					if e != nil || string(data) != "keep" {
						t.Fatal("occupied sentinel changed")
					}
				}
				if kind == "published" && len(targets) != 1 {
					t.Fatal("published cleanup repeated")
				}
				current, found, e := st.GetTrackerIntakeOwnership(ctx, rec.ID)
				if e != nil || !found || current.Recovery.CleanupConfirmed != (kind == "published") || current.HoldsCapacity() {
					t.Fatalf("cleanup changed release proof or workspace guard: %+v %v", current, e)
				}
			})
		}
	}
}

func TestTicketOwnershipFailedChatStopPreservesCleanupAndCapacity(t *testing.T) {
	m, st, db, rec, rt, ws := ticketOwnershipFixture(t, "failed", "live", "matching")
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `UPDATE sessions SET session_mode='chat',runtime_handle_id='',runtime_launch_id='',controller_generation='current-controller' WHERE id=?`, rec.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(json_remove(recovery_state,'$.runtimeLaunchId','$.runtimeHandleIds'),'$.controllerPossible',json('true'),'$.controllerGeneration','current-controller') WHERE session_id=?`, rec.ID); err != nil {
		t.Fatal(err)
	}
	launcher := &failingStopChatLauncher{recordingLauncher: &recordingLauncher{}, err: errors.New("controller stop unconfirmed")}
	m.chat = launcher
	before, _, err := st.GetSession(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.Kill(ctx, rec.ID); err == nil {
		t.Error("unconfirmed Chat stop permitted cleanup")
	}
	after, found, err := st.GetSession(ctx, rec.ID)
	if err != nil || !found || !reflect.DeepEqual(before, after) || ws.destroyed != 0 || rt.destroyed != 0 || len(launcher.stopped) != 1 {
		t.Errorf("unconfirmed Chat stop had cleanup effects: rowChanged=%t workspace=%d runtime=%d stops=%v", !reflect.DeepEqual(before, after), ws.destroyed, rt.destroyed, launcher.stopped)
	}
	seed := rec
	seed.IssueID = "github:acme/mer#next"
	seed.Metadata = domain.SessionMetadata{}
	if _, err = st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}); !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
		t.Fatalf("unconfirmed controller stop freed slot: %v", err)
	}
}
