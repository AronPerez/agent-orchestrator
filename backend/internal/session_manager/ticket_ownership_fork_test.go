package sessionmanager

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/runtime/runtimeselect"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/observe/trackerintake"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestTicketHandledChatStopGuardsTeardown(t *testing.T) {
	for _, entry := range []string{"Kill", "RequestKill", "RequestKill background", "RollbackSpawn", "CommitTransfer", "keepWorkspace"} {
		t.Run(entry, func(t *testing.T) {
			m, st, _, rec, rt, ws := ticketOwnershipFixture(t, "pending", "live", "matching")
			ctx := context.Background()
			workspace := filepath.Join(m.dataDir, "worktrees", "delivered")
			if err := os.MkdirAll(workspace, 0700); err != nil {
				t.Fatal(err)
			}
			sentinel := filepath.Join(workspace, "sentinel")
			if err := os.WriteFile(sentinel, []byte("keep"), 0600); err != nil {
				t.Fatal(err)
			}
			rec.Metadata.WorkspacePath = workspace
			if err := st.UpdateSession(ctx, rec); err != nil {
				t.Fatal(err)
			}
			recovery := trackerIntakeRecoveryForWorkspace(workspaceInfo(rec))
			recovery.RuntimeLaunchID, recovery.RuntimeHandleIDs = "row-launch", []string{"row-runtime"}
			recovery.DeliveryPossible = true
			if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, recovery); err != nil {
				t.Fatal(err)
			}
			lcm := lifecycle.New(st, nil)
			if err := lcm.ApplyActivitySignal(ctx, rec.ID, ports.ActivitySignal{Valid: true, State: domain.ActivityIdle,
				AgentSessionID: "delivered-native", LaunchID: "row-launch", LatestUserPrompt: "initial task", LatestAssistantUpdate: "delivered"}); err != nil {
				t.Fatal(err)
			}
			rt.fencedResult = ports.FencedProbeResult{}
			rt.aliveByHandle = map[string]bool{"row-runtime": true}
			rt.exitedLaunches = map[string]bool{"row-launch": true}
			if err := m.recordAgentExited(ctx, rec); err != nil {
				t.Fatal(err)
			}
			rec, _, err := st.GetSession(ctx, rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := m.checkSessionHealth(ctx, rec); err != nil {
				t.Fatal(err)
			}
			handled, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
			if err != nil || !found || handled.Pending || handled.Recovery.Failed != "" || !handled.Recovery.DeliveryPossible ||
				len(handled.Recovery.StoppedAgents) != 1 || !handled.RequiresResourceProof() || !rt.aliveByHandle["row-runtime"] {
				t.Fatalf("delivered terminal did not become handled with a retained host: %+v found=%t err=%v", handled, found, err)
			}
			chat := &recordingLauncher{providerConversationID: "delivered-native"}
			chat.afterReady = func() { chat.live = true }
			m.chat = chat
			m.agents = singleAgent{agent: transitionAgent{}}
			m.lcm = lcm
			transition, err := m.StartInterfaceTransition(ctx, rec.ID, domain.SessionModeChat,
				domain.SessionInterfaceTransitionInterrupt, domain.SessionInterfaceTransitionHistoryStrict)
			if err != nil {
				t.Fatal(err)
			}
			m.transitionMu.Lock()
			run := m.transitions[rec.ID]
			m.transitionMu.Unlock()
			if run != nil {
				select {
				case <-run.done:
				case <-time.After(5 * time.Second):
					t.Fatal("terminal to Chat transition did not finish")
				}
			}
			settled, found, err := st.GetSessionInterfaceTransition(ctx, transition.ID)
			if err != nil || !found || settled.Phase != domain.SessionInterfaceTransitionCompleted ||
				len(chat.started) != 1 || chat.started[0].ProviderConversationID != "delivered-native" ||
				chat.started[0].HistoryMode != ports.ChatHistoryRequired || rt.aliveByHandle["row-runtime"] {
				t.Fatalf("real terminal to Chat switch failed: %+v found=%t err=%v", settled, found, err)
			}
			project, _, err := st.GetProject(ctx, string(rec.ProjectID))
			if err != nil {
				t.Fatal(err)
			}
			marker := filepath.Join(workspace, "cleanup-ran")
			if entry == "RequestKill background" {
				project.Config.PreRemove = []string{"touch cleanup-ran"}
				if err := st.UpsertProject(ctx, project); err != nil {
					t.Fatal(err)
				}
			}
			var jobs []func()
			m.runBackground = func(job func()) { jobs = append(jobs, job) }
			ws.destroyInfoHook = func(info ports.WorkspaceInfo) {
				if info.Path != workspace {
					t.Fatalf("teardown targeted a different workspace: %+v", info)
				}
				if ws.destroyErr == nil {
					if err := os.RemoveAll(info.Path); err != nil {
						t.Fatal(err)
					}
				}
			}
			transferID := "delivered-transfer"
			dest := domain.SessionTransferDestination{HostID: "destination", ProjectID: "destination-project", SessionID: "destination-session"}
			if entry == "CommitTransfer" {
				if err := transferable(*handled.Session, project); err != nil {
					t.Fatal(err)
				}
				if err := st.RecordPendingTransfer(ctx, rec.ID, domain.SessionMovedTo{
					TransferID: transferID, HostID: dest.HostID, ProjectID: dest.ProjectID,
				}, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			before, found, err := st.GetSession(ctx, rec.ID)
			if err != nil || !found || before.IsTerminated || before.Mode != domain.SessionModeChat ||
				before.Metadata.ControllerGeneration == "" || !chat.HasLiveChatController(rec.ID) {
				t.Fatalf("Chat controller not live before stop: %+v found=%t err=%v", before, found, err)
			}
			ownership, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
			if err != nil || !found || ownership.Pending || ownership.Recovery.Failed != "" || len(ownership.Recovery.StoppedAgents) != 1 {
				t.Fatalf("switch lost handled ownership: %+v found=%t err=%v", ownership, found, err)
			}
			chat.stopErr = errors.New("controller stop unconfirmed")
			switch entry {
			case "Kill":
				_, err = m.Kill(ctx, rec.ID)
			case "RequestKill", "RequestKill background":
				var result KillResult
				result, err = m.RequestKill(ctx, rec.ID)
				if result.Freed || result.CleanupPending {
					t.Errorf("failed stop accepted cleanup: %+v", result)
				}
			case "RollbackSpawn":
				_, _, err = m.RollbackSpawn(ctx, rec.ID)
			case "CommitTransfer":
				_, err = m.CommitTransfer(ctx, rec.ID, transferID, dest)
			case "keepWorkspace":
				_, err = m.kill(ctx, rec.ID, keepWorkspace, nil, nil)
			}
			if !errors.Is(err, ports.ErrChatRecoveryInconclusive) {
				t.Errorf("unconfirmed Chat stop did not refuse teardown: %v", err)
			}
			after, found, err := st.GetSession(ctx, rec.ID)
			if err != nil || !found || !reflect.DeepEqual(before, after) {
				t.Errorf("failed stop changed the live row: terminated=%t revision=%d/%d found=%t err=%v", after.IsTerminated, before.Revision, after.Revision, found, err)
			}
			afterOwner, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
			if err != nil || !found || !reflect.DeepEqual(ownership, afterOwner) {
				t.Errorf("failed stop changed ownership evidence: %+v found=%t err=%v", afterOwner, found, err)
			}
			if len(chat.stopped) != 1 || !chat.HasLiveChatController(rec.ID) || ws.destroyed != 0 || ws.stashCalls != 0 || len(jobs) != 0 {
				t.Errorf("failed stop had teardown effects: stops=%v live=%t destroy=%d stash=%d background=%d", chat.stopped, chat.live, ws.destroyed, ws.stashCalls, len(jobs))
			}
			if data, err := os.ReadFile(sentinel); err != nil || string(data) != "keep" {
				t.Errorf("failed stop removed live workspace: data=%q err=%v", data, err)
			}
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("failed stop ran cleanup commands: %v", err)
			}
			if entry == "CommitTransfer" {
				if _, err := os.Stat(filepath.Join(m.dataDir, "transfers", transferID, "cleanup.json")); err != nil {
					t.Errorf("failed stop finished transfer archive cleanup: %v", err)
				}
			}
			if t.Failed() {
				return
			}
			if result, err := m.Cleanup(ctx, rec.ProjectID); err != nil || len(result.Cleaned)+len(result.AlreadyGone)+len(result.Skipped) != 0 {
				t.Fatalf("cleanup revisited the live row: %+v err=%v", result, err)
			}
			if err := m.ReconcileWorkspaceCleanup(ctx); err != nil {
				t.Fatal(err)
			}
			if err := m.DeleteSession(ctx, rec.ID, true); !errors.Is(err, ErrSessionNotTerminated) {
				t.Fatalf("cleanup-first delete accepted a live row: %v", err)
			}
			if _, refusal := m.cleanupWorkspaceUnderGate(ctx, after, workspaceInfo(after)); !refusal.refused() {
				t.Fatal("requested cleanup accepted a live Chat controller")
			}
			preserved, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
			if err != nil || !found || !reflect.DeepEqual(ownership, preserved) || ws.destroyed != 0 || len(jobs) != 0 {
				t.Fatalf("cleanup routes changed live ownership: %+v found=%t destroy=%d background=%d err=%v", preserved, found, ws.destroyed, len(jobs), err)
			}
			if data, err := os.ReadFile(sentinel); err != nil || string(data) != "keep" {
				t.Fatalf("cleanup routes removed live workspace: data=%q err=%v", data, err)
			}
			chat.stopErr, chat.live = nil, false
			if entry == "CommitTransfer" {
				if _, err := m.CommitTransfer(ctx, rec.ID, transferID, dest); err != nil {
					t.Fatal(err)
				}
			} else if freed, err := m.Kill(ctx, rec.ID); err != nil || !freed {
				t.Fatalf("confirmed stop did not permit cleanup: freed=%t err=%v", freed, err)
			}
			ended, found, err := st.GetSession(ctx, rec.ID)
			if err != nil || !found || !ended.IsTerminated || len(chat.stopped) != 2 || ws.destroyed != 1 || ws.stashCalls != 0 {
				t.Fatalf("confirmed cleanup failed: terminated=%t stops=%v destroy=%d stash=%d err=%v", ended.IsTerminated, chat.stopped, ws.destroyed, ws.stashCalls, err)
			}
			if _, err := os.Stat(workspace); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("confirmed cleanup left the workspace: %v", err)
			}
			finalOwner, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
			if err != nil || !found || finalOwner.Pending || finalOwner.Recovery.Failed != "" || !reflect.DeepEqual(ownership.Recovery, finalOwner.Recovery) {
				t.Fatalf("cleanup changed handled claim semantics: %+v found=%t err=%v", finalOwner, found, err)
			}
		})
	}
}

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
	if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(recovery_state,'$.capacityReleased',json('true'),'$.releasedRuntimeLaunchId','row-launch','$.releasedRuntimeHandleIds',json('["row-runtime"]'),'$.completedOwners',json('[{"handleId":"row-runtime","launchId":"row-launch"}]')) WHERE session_id=?`, rec.ID); err != nil {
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
	if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(recovery_state,'$.capacityReleased',json('true'),'$.releasedRuntimeLaunchId','row-launch','$.releasedRuntimeHandleIds',json('["row-runtime"]'),'$.completedOwners',json('[{"handleId":"row-runtime","launchId":"row-launch"}]')) WHERE session_id=?`, rec.ID); err != nil {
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
			if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(json_remove(recovery_state,'$.runtimeLaunchId','$.runtimeHandleIds'),'$.deliveryPossible',json('true'),'$.controllerPossible',json('true'),'$.controllerGeneration','old-controller','$.capacityReleased',json('true'),'$.releasedControllerGeneration','old-controller','$.completedOwners',json('[{"controllerGeneration":"old-controller"}]')) WHERE session_id=?`, rec.ID); err != nil {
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
			if err != nil || !found || owner.HoldsCapacity() != (proof == "unknown reservation") {
				t.Fatal("capacity did not match independently completed teardown")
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

func TestTicketReleaseOrderingQuitFailureKeepsOwners(t *testing.T) {
	for _, state := range []string{"pending", "failed", "pending then health"} {
		for _, probe := range []string{"exited child", "inconclusive"} {
			t.Run(state+"/"+probe, func(t *testing.T) {
				claim := state
				if state == "pending then health" {
					claim = "pending"
				}
				m, st, _, rec, rt, ws := ticketOwnershipFixture(t, claim, "live", "matching")
				ctx := context.Background()
				rec.Activity.State = domain.ActivityExited
				if err := st.UpdateSession(ctx, rec); err != nil {
					t.Fatal(err)
				}
				rt.aliveByHandle = map[string]bool{"row-runtime": true}
				rt.destroyErr = errors.New("terminal host did not stop")
				rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactExited}
				if probe == "inconclusive" {
					rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed}
				}
				if err := m.StopAgentsForQuit(ctx); err == nil {
					t.Fatal("fixture failed to inject desktop quit stop failure")
				}
				current, found, err := st.GetSession(ctx, rec.ID)
				if err != nil || !found || !current.RuntimeReleased() || !rt.aliveByHandle["row-runtime"] {
					t.Fatalf("quit did not retain actual stop intent and host: %+v %v", current, err)
				}
				quitDestroys := rt.destroyed
				if state == "pending then health" {
					_ = m.checkSessionHealth(ctx, current)
					owner, _, e := st.GetTrackerIntakeOwnership(ctx, rec.ID)
					if e != nil {
						t.Fatal(e)
					}
					if owner.Recovery.CapacityReleased && probe == "inconclusive" {
						t.Error("health promoted intent/child exit into completed release")
					}
				}
				for restart := range 2 {
					next := New(Deps{Store: st, Runtime: rt, Workspace: ws, Agents: fakeAgents{}, Lifecycle: lifecycle.New(st, nil), DataDir: m.dataDir, BackgroundContext: ctx})
					if err := next.PrepareTrackerIntake(ctx); err != nil {
						t.Fatal(err)
					}
					owner, found, e := st.GetTrackerIntakeOwnership(ctx, rec.ID)
					if e != nil || !found {
						t.Fatal(e)
					}
					if owner.HoldsCapacity() == (probe == "exited child") {
						t.Errorf("restart%d treated pre-stop row marker as release", restart)
					}
					for _, action := range []ticketOwnershipAction{ticketCleanup, ticketRelaunch} {
						if _, _, e = next.checkTicketOwnership(ctx, rec.ID, action); e == nil {
							t.Errorf("restart%d action%d skipped unconfirmed host", restart, action)
						}
					}
					if rt.destroyed != quitDestroys || ws.destroyed != 0 || rt.created != 0 {
						t.Fatal("restart/proof check changed resources")
					}
					m = next
				}
				seed := rec
				seed.Metadata = domain.SessionMetadata{}
				seed.IsTerminated = false
				seed.IssueID = "github:acme/mer#next"
				if _, err = st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}); (probe == "inconclusive" && !errors.Is(err, ports.ErrAutomatedSessionCapacity)) || (probe == "exited child" && err != nil) {
					t.Errorf("failed quit freed transactional capacity: %v", err)
				}
				_, _, _ = m.RollbackSpawn(ctx, rec.ID)
				if rt.destroyed != quitDestroys || ws.destroyed != 0 || rt.created != 0 {
					t.Error("rollback skipped the unconfirmed owner")
				}
			})
		}
	}
}

func TestTicketReleaseOrderingDoesNotInferCompletion(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, kind := range []string{"row intent", "legacy release", "extra handle", "partial completion", "other generation"} {
			t.Run(state+"/"+kind, func(t *testing.T) {
				m, st, _, rec, rt, _ := ticketOwnershipFixture(t, "pending", "live", "matching")
				ctx := context.Background()
				rec.Activity.State = domain.ActivityExited
				if err := st.UpdateSession(ctx, rec); err != nil {
					t.Fatal(err)
				}
				owner := trackerIntakeRecoveryForWorkspace(workspaceInfo(rec))
				owner.RuntimeLaunchID = "row-launch"
				owner.RuntimeHandleIDs = []string{"row-runtime"}
				switch kind {
				case "row intent":
					if ok, e := st.SetSessionRuntimeReleased(ctx, rec.ID, "row-launch"); e != nil || !ok {
						t.Fatal(e)
					}
				case "legacy release":
					owner.CapacityReleased = true
					owner.ReleasedRuntimeLaunchID = "row-launch"
					owner.ReleasedRuntimeHandleIDs = []string{"row-runtime"}
				case "extra handle":
					owner.RuntimeHandleIDs = append(owner.RuntimeHandleIDs, "absent-extra")
					owner.CapacityReleased = true
					owner.ReleasedRuntimeLaunchID = "row-launch"
					owner.ReleasedRuntimeHandleIDs = []string{"row-runtime"}
				case "partial completion":
					owner.RuntimeHandleIDs = append(owner.RuntimeHandleIDs, "absent-extra")
					owner.RuntimeTeardownCompletedLaunchID = "row-launch"
					owner.RuntimeTeardownCompletedHandleIDs = []string{"row-runtime"}
				case "other generation":
					owner.RuntimeLaunchID = "other-launch"
					owner.RuntimeHandleIDs = []string{"absent-other"}
					owner.CapacityReleased = true
					owner.ReleasedRuntimeLaunchID = "row-launch"
					owner.ReleasedRuntimeHandleIDs = []string{"row-runtime"}
				}
				if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, owner); err != nil {
					t.Fatal(err)
				}
				if state == "failed" {
					if err := st.FailTrackerIntakeSession(ctx, rec.ID, time.Now()); err != nil {
						t.Fatal(err)
					}
				}
				rt.aliveByHandle = map[string]bool{"row-runtime": true}
				rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactExited}
				rt.fencedResults = map[string]ports.FencedProbeResult{"absent-extra": {Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}, "absent-other": {Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}}
				if err := m.markTrackerIntakeCapacityReleased(ctx, rec.ID); err != nil {
					t.Errorf("independent agent stop proof refused: %v", err)
				}
				after, _, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
				if err != nil {
					t.Fatal(err)
				}
				if after.HoldsCapacity() {
					t.Error("exact stopped agents retained slot")
				}
				for _, o := range after.Owners() {
					if o.HandleID == "row-runtime" && o.Released {
						t.Error("child exit inferred host teardown")
					}
				}
				var raw map[string]any
				if err = json.Unmarshal([]byte(after.RecoveryState), &raw); err != nil {
					t.Fatal(err)
				}
				if raw["runtimeTeardownCompletedLaunchId"] == "other-launch" {
					t.Error("inferred completion of a different reserved generation")
				}
			})
		}
	}
}

func TestTicketReleaseOrderingMissingChatAdapterIsNotStopped(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		t.Run(state, func(t *testing.T) {
			m, st, db, rec, _, ws := ticketOwnershipFixture(t, state, "live", "matching")
			ctx := context.Background()
			if _, err := db.ExecContext(ctx, `UPDATE sessions SET session_mode='chat',runtime_handle_id='',runtime_launch_id='',controller_generation='controller-A' WHERE id=?`, rec.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(json_remove(recovery_state,'$.runtimeLaunchId','$.runtimeHandleIds'),'$.controllerPossible',json('true'),'$.controllerGeneration','controller-A') WHERE session_id=?`, rec.ID); err != nil {
				t.Fatal(err)
			}
			current, _, err := st.GetSession(ctx, rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err = m.stopSourceController(ctx, current); err == nil {
				t.Error("missing adapter reported confirmed controller stop")
			}
			if err = m.markTrackerIntakeCapacityReleasedAfterControllerStop(ctx, rec.ID); err == nil {
				t.Error("missing adapter persisted controller stop proof")
			}
			o, _, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
			if err != nil || !o.HoldsCapacity() || ws.destroyed != 0 {
				t.Fatalf("missing Chat adapter cleared owner: %+v %v", o, err)
			}
		})
	}
}

func TestTicketReleaseOrderingExplicitResumeBoundary(t *testing.T) {
	for _, variant := range []string{"in place", "implicit restore", "no restarter", "selected terminal host", "unsafe restarter", "unknown", "replacement", "intent", "extra handle", "failed", "occupancy changed"} {
		t.Run(variant, func(t *testing.T) {
			ctx := context.Background()
			st := newFakeStore()
			id := domain.SessionID("mer-1")
			issue := domain.IssueID("github:acme/mer#119")
			rec := domain.SessionRecord{ID: id, ProjectID: "mer", IssueID: issue, Kind: domain.KindWorker, Harness: domain.HarnessCodex, Activity: domain.Activity{State: domain.ActivityExited}, Metadata: domain.SessionMetadata{WorkspacePath: "/ws/mer-1", Branch: "b", Prompt: "continue the task", RuntimeHandleID: "h1", RuntimeLaunchID: "stopped-launch"}}
			st.sessions[id] = rec
			st.trackerIntakePending["mer\x00"+string(issue)] = id
			r := domain.TrackerIntakeRecoveryReservation{WorkspacePath: "/ws/mer-1", RuntimeLaunchID: "stopped-launch", RuntimeHandleIDs: []string{"h1"}, CapacityReleased: true, ReleasedRuntimeLaunchID: "stopped-launch", CleanupConfirmed: true}
			base := &fakeRuntime{aliveByHandle: map[string]bool{"h1": true}, exitedLaunches: map[string]bool{"stopped-launch": true}}
			if variant == "unknown" {
				base.exitedLaunches = nil
				base.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed}
			}
			if variant == "replacement" {
				r.RuntimeLaunchID = "other"
			}
			if variant == "intent" {
				rec.Metadata.RuntimeReleasedLaunchID = rec.Metadata.RuntimeLaunchID
				st.sessions[id] = rec
			}
			if variant == "extra handle" {
				r.RuntimeHandleIDs = append(r.RuntimeHandleIDs, "unproved")
			}
			if variant == "failed" {
				delete(st.trackerIntakePending, "mer\x00"+string(issue))
				st.trackerIntakeHandled["mer\x00"+string(issue)] = id
				r.Failed = "interrupted"
			}
			st.trackerIntakeRecovery[id] = r
			restart := &fakeRestartRuntime{fakeRuntime: base, restartErr: fakeRuntimeEffectError{err: errors.New("sentinel before effect"), effect: ports.RuntimeEffectNone}}
			var rt runtimeController = restart
			if variant == "no restarter" {
				rt = base
			}
			if variant == "selected terminal host" {
				rt = runtimeselect.New(filepath.Join(t.TempDir(), "running.json"))
			}
			if variant == "unsafe restarter" {
				rt = &unsafeTicketRestart{fakeRestartRuntime: restart}
			}
			if variant == "occupancy changed" {
				rt = &changingTicketRestart{fakeRestartRuntime: restart, store: st, id: id}
			}
			ws := &fakeWorkspace{}
			m := New(Deps{Runtime: rt, Store: st, Workspace: ws, Agents: singleAgent{agent: &recordingAgent{}}, Messenger: &fakeMessenger{}, Lifecycle: &fakeLCM{store: st}, LookPath: func(string) (string, error) { return "/bin/true", nil }})
			var resumeErr error
			if variant == "implicit restore" {
				_, resumeErr = m.RestoreWithMode(ctx, id)
			} else {
				_, resumeErr = m.ResumeAgentWithMode(ctx, id)
				if variant == "selected terminal host" {
					if resumeErr == nil || !strings.Contains(resumeErr.Error(), "requires an in-place runtime restarter") {
						t.Fatalf("ResumeAgentWithMode error = %v", resumeErr)
					}
					if !reflect.DeepEqual(st.sessions[id], rec) || !reflect.DeepEqual(st.trackerIntakeRecovery[id], r) {
						t.Fatal("unsupported Resume changed the session or pending claim")
					}
				}
			}
			want := 0
			if variant == "in place" {
				want = 1
			}
			if restart.restarted != want || base.destroyed != 0 || base.created != 0 {
				t.Errorf("restart=%d want=%d destroy/create=%d/%d error=%v", restart.restarted, want, base.destroyed, base.created, resumeErr)
			}
			if variant != "in place" && ws.destroyed != 0 {
				t.Error("refused operation destroyed workspace")
			}
			if variant == "in place" && !reflect.DeepEqual(st.trackerIntakeRecovery[id], r) {
				t.Error("no-effect restart changed fence")
			}
		})
	}
}

func (r *fakeRestartRuntime) Restart(_ context.Context, handle ports.RuntimeHandle, cfg ports.RuntimeConfig) (ports.RuntimeHandle, error) {
	if r.onRestart != nil {
		r.onRestart()
	}
	r.restarted++
	r.lastCfg = cfg
	if r.restartErr != nil {
		return ports.RuntimeHandle{}, r.restartErr
	}
	if r.aliveByHandle == nil {
		r.aliveByHandle = map[string]bool{}
	}
	r.aliveByHandle[handle.ID] = true
	return handle, nil
}

type unsafeTicketRestart struct{ *fakeRestartRuntime }

func (*unsafeTicketRestart) CanRestartInPlace(ports.RuntimeHandle) bool { return false }

type changingTicketRestart struct {
	*fakeRestartRuntime
	store  *fakeStore
	id     domain.SessionID
	checks int
}

func (r *changingTicketRestart) IsAlive(ctx context.Context, h ports.RuntimeHandle) (bool, error) {
	r.checks++
	if r.checks >= 2 {
		rec := r.store.sessions[r.id]
		rec.Metadata.RuntimeLaunchID = "replacement"
		r.store.sessions[r.id] = rec
	}
	return r.fakeRuntime.IsAlive(ctx, h)
}

func ticketTestHasStoppedOwner(r domain.TrackerIntakeRecoveryReservation, handle, launch string) bool {
	data, _ := json.Marshal(r)
	var value struct {
		Owners []struct {
			Handle string `json:"handleId"`
			Launch string `json:"launchId"`
		} `json:"completedOwners"`
	}
	_ = json.Unmarshal(data, &value)
	for _, owner := range value.Owners {
		if owner.Handle == handle && owner.Launch == launch {
			return true
		}
	}
	return false
}

func TestTicketReleaseOrderingPartialProofWriteFailureHolds(t *testing.T) {
	m, st, db, rec, rt, ws := ticketOwnershipFixture(t, "pending", "live", "matching")
	ctx := context.Background()
	r, _, err := st.GetPendingTrackerIntakeRecovery(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.RuntimeHandleIDs = append(r.RuntimeHandleIDs, "unresolved")
	r.CapacityReleased = true
	r.ReleasedRuntimeLaunchID = "row-launch"
	if err = st.ReserveTrackerIntakeRecovery(ctx, rec.ID, r); err != nil {
		t.Fatal(err)
	}
	rt.fencedResults = map[string]ports.FencedProbeResult{"row-runtime": {Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}, "unresolved": {Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed}}
	rt.aliveByHandle = map[string]bool{"unresolved": true}
	if _, err = db.ExecContext(ctx, `CREATE TRIGGER fail_owner_proof BEFORE UPDATE OF recovery_state ON tracker_intake_handled WHEN json_extract(NEW.recovery_state,'$.completedOwners') IS NOT NULL BEGIN SELECT RAISE(FAIL,'completion write failed'); END`); err != nil {
		t.Fatal(err)
	}
	if err = m.PrepareTrackerIntake(ctx); err == nil {
		t.Fatal("failed completion write opened dispatch")
	}
	o, _, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !o.HoldsCapacity() || ticketTestHasStoppedOwner(o.Recovery, "row-runtime", "row-launch") {
		t.Fatal("failed write released proof")
	}
	if _, err = db.ExecContext(ctx, `DROP TRIGGER fail_owner_proof`); err != nil {
		t.Fatal(err)
	}
	if err = m.PrepareTrackerIntake(ctx); err != nil {
		t.Fatal(err)
	}
	o, _, err = st.GetTrackerIntakeOwnership(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !o.HoldsCapacity() || !ticketTestHasStoppedOwner(o.Recovery, "row-runtime", "row-launch") || ticketTestHasStoppedOwner(o.Recovery, "unresolved", "row-launch") {
		t.Fatalf("partial proof was lost or widened: %+v", o.Recovery)
	}
	for _, action := range []ticketOwnershipAction{ticketCleanup, ticketRelaunch} {
		if _, _, err = m.checkTicketOwnership(ctx, rec.ID, action); err == nil {
			t.Errorf("partial proof bypassed action%d", action)
		}
	}
	if _, _, err = m.RollbackSpawn(ctx, rec.ID); err == nil {
		t.Error("partial proof bypassed rollback")
	}
	seed := domain.SessionRecord{ProjectID: "mer", IssueID: "github:acme/mer#2", Kind: domain.KindWorker, Harness: domain.HarnessFake, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if _, err = st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}); !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
		t.Errorf("partial capacity: %v", err)
	}
	rt.fencedResults["unresolved"] = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactExited}
	rt.aliveByHandle["unresolved"] = false
	next := New(Deps{Store: st, Runtime: rt, Workspace: ws})
	if err = next.PrepareTrackerIntake(ctx); err != nil {
		t.Fatal(err)
	}
	o, _, err = st.GetTrackerIntakeOwnership(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if o.HoldsCapacity() || !ticketTestHasStoppedOwner(o.Recovery, "row-runtime", "row-launch") || !ticketTestHasStoppedOwner(o.Recovery, "unresolved", "row-launch") {
		t.Fatalf("independent completion failed: %+v", o.Recovery)
	}
	if _, err = st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}); err != nil {
		t.Fatal(err)
	}
	if rt.destroyed != 0 || rt.created != 0 || ws.destroyed != 0 {
		t.Fatal("fresh proof performed cleanup")
	}
}

func TestTicketReleaseOrderingKillDoesNotOmitIntentRow(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		t.Run(state, func(t *testing.T) {
			m, st, _, rec, rt, ws := ticketOwnershipFixture(t, state, "live", "replacement")
			ctx := context.Background()
			rec.Activity.State = domain.ActivityExited
			if err := st.UpdateSession(ctx, rec); err != nil {
				t.Fatal(err)
			}
			if ok, err := st.SetSessionRuntimeReleased(ctx, rec.ID, "row-launch"); err != nil || !ok {
				t.Fatal(err)
			}
			rt.fencedResults = map[string]ports.FencedProbeResult{"reserved-runtime": {Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}, "row-runtime": {Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed}}
			rt.aliveByHandle = map[string]bool{"row-runtime": true}
			if _, err := m.Kill(ctx, rec.ID); err == nil {
				t.Error("Kill omitted intent-marked row owner")
			}
			after, _, err := st.GetSession(ctx, rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			if after.IsTerminated || rt.destroyed != 0 || rt.created != 0 || ws.destroyed != 0 {
				t.Errorf("collateral effects terminated=%t destroy/create/ws=%d/%d/%d", after.IsTerminated, rt.destroyed, rt.created, ws.destroyed)
			}
		})
	}
}

func TestTicketReleaseOrderingSlotNeverAuthorizesResources(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, probe := range []string{"dead child", "live child", "unknown"} {
			for _, hint := range []string{"row intent", "legacy ledger"} {
				t.Run(state+"/"+probe+"/"+hint, func(t *testing.T) {
					m, st, db, rec, rt, ws := ticketOwnershipFixture(t, state, "live", "matching")
					ctx := context.Background()
					rec.Activity.State = domain.ActivityExited
					if err := st.UpdateSession(ctx, rec); err != nil {
						t.Fatal(err)
					}
					if hint == "row intent" {
						if ok, err := st.SetSessionRuntimeReleased(ctx, rec.ID, "row-launch"); err != nil || !ok {
							t.Fatal(err)
						}
					} else {
						if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(recovery_state,'$.capacityReleased',json('true'),'$.releasedRuntimeLaunchId','row-launch','$.releasedRuntimeHandleIds',json('["row-runtime"]')) WHERE session_id=?`, rec.ID); err != nil {
							t.Fatal(err)
						}
					}
					rt.aliveByHandle = map[string]bool{"row-runtime": true}
					rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactExited}
					if probe == "live child" {
						rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedAlive, Reason: ports.FencedReasonExactMatch}
					}
					if probe == "unknown" {
						rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed}
					}
					for restart := 0; restart < 2; restart++ {
						if restart > 0 {
							m = New(Deps{Store: st, Runtime: rt, Workspace: ws, Agents: fakeAgents{}, Messenger: &fakeMessenger{}, Lifecycle: lifecycle.New(st, nil)})
						}
						if err := m.PrepareTrackerIntake(ctx); err != nil {
							t.Fatal(err)
						}
						o, _, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
						if err != nil {
							t.Fatal(err)
						}
						free := probe == "dead child"
						if o.HoldsCapacity() == free || o.Recovery.CapacityReleased != free {
							t.Errorf("slot free=%t hold=%t marker=%t", free, o.HoldsCapacity(), o.Recovery.CapacityReleased)
						}
						for _, owner := range o.Owners() {
							if owner.Released {
								t.Error("agent slot proof became host teardown proof")
							}
						}
						for _, action := range []ticketOwnershipAction{ticketCleanup, ticketRelaunch} {
							if _, _, err = m.checkTicketOwnership(ctx, rec.ID, action); err == nil {
								t.Errorf("free slot authorized action%d", action)
							}
						}
					}
					seed := domain.SessionRecord{ProjectID: "mer", IssueID: "github:acme/mer#2", Kind: domain.KindWorker, Harness: domain.HarnessFake, CreatedAt: time.Now(), UpdatedAt: time.Now()}
					_, err := st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1})
					if (probe == "dead child" && err != nil) || (probe != "dead child" && !errors.Is(err, ports.ErrAutomatedSessionCapacity)) {
						t.Errorf("slot admission: %v", err)
					}
					_, _ = m.RestoreWithMode(ctx, rec.ID)
					if probe != "live child" {
						_, _, _ = m.RollbackSpawn(ctx, rec.ID)
					}
					_, _ = m.Cleanup(ctx, "mer")
					if rt.created != 0 || rt.destroyed != 0 || ws.destroyed != 0 || ws.createCount != 0 || len(ws.restoreConfigs) != 0 {
						t.Fatal("slot credit permitted resource side effects")
					}
				})
			}
		}
	}
}

type ticketHealthTracker struct{ ports.Tracker }

func (ticketHealthTracker) List(context.Context, domain.TrackerRepo, domain.ListFilter) ([]domain.Issue, error) {
	return []domain.Issue{{ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: "acme/mer#2"}, State: domain.IssueOpen, Assignees: []string{"alice"}}, {ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: "acme/mer#3"}, State: domain.IssueOpen, Assignees: []string{"alice"}}}, nil
}

type ticketHealthSpawner func(context.Context, ports.SpawnConfig) (domain.Session, int, int, error)

func (f ticketHealthSpawner) Spawn(ctx context.Context, cfg ports.SpawnConfig) (domain.Session, int, int, error) {
	return f(ctx, cfg)
}

func TestTicketReleaseOrderingHealthPromotionRetainsHostFence(t *testing.T) {
	for _, delivered := range []bool{false, true} {
		t.Run(fmt.Sprint(delivered), func(t *testing.T) {
			m, st, _, rec, rt, ws := ticketOwnershipFixture(t, "pending", "live", "matching")
			ctx := context.Background()
			r, _, err := st.GetPendingTrackerIntakeRecovery(ctx, rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			r.DeliveryPossible = delivered
			if err = st.ReserveTrackerIntakeRecovery(ctx, rec.ID, r); err != nil {
				t.Fatal(err)
			}
			rt.aliveByHandle = map[string]bool{"row-runtime": true}
			rt.exitedLaunches = map[string]bool{"row-launch": true}
			rt.fencedResult = ports.FencedProbeResult{}
			if err = m.recordAgentExited(ctx, rec); err != nil {
				t.Fatal(err)
			}
			rec, _, err = st.GetSession(ctx, rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err = m.checkSessionHealth(ctx, rec); err != nil {
				t.Fatal(err)
			}
			o, _, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			if o.Pending == delivered || o.HoldsCapacity() || !o.Recovery.CapacityReleased {
				t.Fatalf("health disposition/slot: %+v", o)
			}
			if delivered {
				handled, e := st.ListTrackerIntakeHandled(ctx, "mer")
				if e != nil || len(handled) != 1 {
					t.Fatal(e)
				}
				data, _ := json.Marshal(handled[0].Recovery)
				if !bytes.Contains(data, []byte("stoppedAgents")) {
					t.Errorf("store projection lost exact stopped owner: %s", data)
				}
			}
			for restart := 0; restart < 2; restart++ {
				if restart > 0 {
					m = New(Deps{Store: st, Runtime: rt, Workspace: ws, Agents: fakeAgents{}, Messenger: &fakeMessenger{}, Lifecycle: lifecycle.New(st, nil)})
					if err = m.PrepareTrackerIntake(ctx); err != nil {
						t.Fatal(err)
					}
				}
				for _, action := range []ticketOwnershipAction{ticketCleanup, ticketRelaunch} {
					if _, _, err = m.checkTicketOwnership(ctx, rec.ID, action); err == nil {
						t.Errorf("handled dead child bypassed host proof on action%d", action)
					}
				}
				_, _ = m.RestoreWithMode(ctx, rec.ID)
				_, _, _ = m.RollbackSpawn(ctx, rec.ID)
				_, _ = m.Cleanup(ctx, "mer")
			}
			if rt.destroyed != 0 || rt.created != 0 || ws.destroyed != 0 || len(ws.restoreConfigs) != 0 {
				t.Fatal("health promotion granted resource clearance")
			}
			project, _, err := st.GetProject(ctx, "mer")
			if err != nil {
				t.Fatal(err)
			}
			project.RepoOriginURL = "https://github.com/acme/mer.git"
			project.Config.TrackerIntake = domain.TrackerIntakeConfig{Enabled: true, Assignee: "alice", Limits: domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}}
			if err = st.UpsertProject(ctx, project); err != nil {
				t.Fatal(err)
			}
			attempts := 0
			spawn := ticketHealthSpawner(func(ctx context.Context, cfg ports.SpawnConfig) (domain.Session, int, int, error) {
				attempts++
				_, e := st.CreateTrackerIntakeSession(ctx, domain.SessionRecord{ProjectID: "mer", IssueID: cfg.IssueID, Kind: domain.KindWorker, Harness: domain.HarnessFake, CreatedAt: time.Now(), UpdatedAt: time.Now()}, *cfg.TrackerIntakeLimits)
				return domain.Session{}, 0, 0, e
			})
			watcher := trackerintake.New(trackerintake.SingleTrackerResolver{Adapter: ticketHealthTracker{}}, st, spawn, trackerintake.Config{Logger: m.logger})
			for range 2 {
				if err = watcher.Poll(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if attempts != 1 {
				t.Errorf("watcher and transaction did not free exactly one slot: %d", attempts)
			}
		})
	}
}

func TestTicketReleaseOrderingLegacyUnknownRetriesWithoutNewSweep(t *testing.T) {
	for _, known := range []bool{false, true} {
		t.Run(fmt.Sprint(known), func(t *testing.T) {
			m, st, db, rec, rt, ws := ticketOwnershipFixture(t, "pending", "live", "matching")
			ctx := context.Background()
			if !known {
				rec.Metadata = domain.SessionMetadata{}
				if err := st.UpdateSession(ctx, rec); err != nil {
					t.Fatal(err)
				}
			}
			r := domain.TrackerIntakeRecoveryReservation{CapacityReleased: true, DeliveryPossible: true}
			if known {
				r.RuntimeLaunchID = "row-launch"
				r.RuntimeHandleIDs = []string{"row-runtime"}
			}
			if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, r); err != nil {
				t.Fatal(err)
			}
			rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed}
			if err := m.PrepareTrackerIntake(ctx); err != nil {
				t.Fatal(err)
			}
			var first string
			if err := db.QueryRowContext(ctx, `SELECT recovery_state FROM tracker_intake_handled WHERE session_id=?`, rec.ID).Scan(&first); err != nil {
				t.Fatal(err)
			}
			if !bytes.Contains([]byte(first), []byte(`"stopProofPending":true`)) {
				t.Fatal("stale credit was removed without a retry hint")
			}
			if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_remove(recovery_state,'$.stopProofPending') WHERE session_id=?`, rec.ID); err != nil {
				t.Fatal(err)
			}
			ignored, _, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !ignored.HoldsCapacity() || ignored.Recovery.CapacityReleased {
				t.Fatal("reader ignoring retry key lost unknown owner")
			}
			if _, _, err = m.checkTicketOwnership(ctx, rec.ID, ticketCleanup); err == nil {
				t.Fatal("reader ignoring key authorized cleanup")
			}
			if _, err = db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=? WHERE session_id=?`, first, rec.ID); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err = m.PrepareTrackerIntake(ctx); err != nil {
					t.Fatal(err)
				}
			}
			var again string
			if err = db.QueryRowContext(ctx, `SELECT recovery_state FROM tracker_intake_handled WHERE session_id=?`, rec.ID).Scan(&again); err != nil || again != first {
				t.Fatalf("inconclusive retries changed JSON: %s %v", again, err)
			}
			seed := domain.SessionRecord{ProjectID: "mer", IssueID: "github:acme/mer#new", Kind: domain.KindWorker, Harness: domain.HarnessFake, CreatedAt: time.Now(), UpdatedAt: time.Now()}
			current, err := st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 2, MaxStartsPerPass: 2})
			if err != nil {
				t.Fatal(err)
			}
			rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}
			if err = m.PrepareTrackerIntake(ctx); err != nil {
				t.Fatal(err)
			}
			o, _, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			if o.HoldsCapacity() == known || o.Recovery.CapacityReleased != known {
				t.Errorf("retry known=%t hold=%t capacity=%t", known, o.HoldsCapacity(), o.Recovery.CapacityReleased)
			}
			if _, pending, e := st.GetPendingTrackerIntakeRecovery(ctx, current.ID); e != nil || !pending {
				t.Fatal("proof retry swept a new start")
			}
			if known && bytes.Contains([]byte(o.RecoveryState), []byte("stopProofPending")) {
				t.Fatal("real proof did not clear retry key")
			}
			if rt.destroyed != 0 || rt.created != 0 || ws.destroyed != 0 {
				t.Fatal("retry mutated resources")
			}
		})
	}
}

type ticketProofSwapStore struct {
	Store
	replacement string
}

func (s *ticketProofSwapStore) RecordTrackerIntakeOwnerProofs(ctx context.Context, o domain.TrackerIntakeOwnership, r domain.TrackerIntakeRecoveryReservation) error {
	writer, ok := s.Store.(interface {
		RecordTrackerIntakeOwnerProofs(context.Context, domain.TrackerIntakeOwnership, domain.TrackerIntakeRecoveryReservation) error
	})
	if !ok {
		return errors.New("proof writer unavailable")
	}
	if err := writer.RecordTrackerIntakeOwnerProofs(ctx, o, r); err != nil {
		return err
	}
	if s.replacement == "row" {
		row, found, err := s.GetSession(ctx, o.SessionID)
		if err != nil || !found {
			return err
		}
		row.Metadata.RuntimeLaunchID = "replacement-launch"
		row.Metadata.RuntimeHandleID = "replacement-host"
		return s.UpdateSession(ctx, row)
	}
	current, pending, err := s.GetPendingTrackerIntakeRecovery(ctx, o.SessionID)
	if err != nil || !pending {
		return err
	}
	current.RuntimeLaunchID = "replacement-launch"
	current.RuntimeHandleIDs = []string{"replacement-host"}
	return s.ReserveTrackerIntakeRecovery(ctx, o.SessionID, current)
}

func TestTicketReleaseOrderingProofWriteReloadRejectsOwnerSwap(t *testing.T) {
	for _, replacement := range []string{"row", "reservation"} {
		t.Run(replacement, func(t *testing.T) {
			m, st, _, rec, rt, ws := ticketOwnershipFixture(t, "pending", "live", "matching")
			ctx := context.Background()
			rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}
			m.store = &ticketProofSwapStore{Store: st, replacement: replacement}
			if _, _, err := m.checkTicketOwnership(ctx, rec.ID, ticketCleanup); err == nil {
				t.Error("ownership swap after proof write was accepted without probing replacement")
			}
			for _, ref := range rt.fencedRefs {
				if ref.Generation == "replacement-launch" {
					t.Error("replacement unexpectedly reverified in stale operation")
				}
			}
			if rt.created != 0 || rt.destroyed != 0 || ws.destroyed != 0 {
				t.Fatal("ownership swap caused resource side effects")
			}
		})
	}
}

func TestTicketReleaseOrderingEveryProofWriterClearsRetryAtomically(t *testing.T) {
	for _, writer := range []string{"runtime teardown", "Chat stop", "slot observation", "resource observation", "failed release"} {
		t.Run(writer, func(t *testing.T) {
			m, st, db, rec, rt, _ := ticketOwnershipFixture(t, "failed", "live", "matching")
			ctx := context.Background()
			if _, err := db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(recovery_state,'$.stopProofPending',json('true')) WHERE session_id=?`, rec.ID); err != nil {
				t.Fatal(err)
			}
			rt.aliveByHandle = map[string]bool{"row-runtime": true}
			rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedAlive, Reason: ports.FencedReasonExactMatch}
			var err error
			switch writer {
			case "runtime teardown":
				err = m.stopSourceRuntime(ctx, ports.FencedRuntimeRef{Handle: ports.RuntimeHandle{ID: "row-runtime"}, SessionID: rec.ID, Generation: "row-launch"})
			case "Chat stop":
				if _, err = db.ExecContext(ctx, `UPDATE sessions SET session_mode='chat',runtime_handle_id='',runtime_launch_id='',controller_generation='controller-A' WHERE id=?`, rec.ID); err != nil {
					t.Fatal(err)
				}
				if _, err = db.ExecContext(ctx, `UPDATE tracker_intake_handled SET recovery_state=json_set(json_remove(recovery_state,'$.runtimeLaunchId','$.runtimeHandleIds'),'$.controllerPossible',json('true'),'$.controllerGeneration','controller-A') WHERE session_id=?`, rec.ID); err != nil {
					t.Fatal(err)
				}
				m.chat = &recordingLauncher{}
				rec, _, err = st.GetSession(ctx, rec.ID)
				if err != nil {
					t.Fatal(err)
				}
				err = m.stopSourceController(ctx, rec)
			case "slot observation":
				rec.Activity.State = domain.ActivityExited
				if err = st.UpdateSession(ctx, rec); err != nil {
					t.Fatal(err)
				}
				rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactExited}
				err = m.markTrackerIntakeCapacityReleased(ctx, rec.ID)
			case "resource observation":
				rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}
				rt.aliveByHandle["row-runtime"] = false
				_, _, err = m.checkTicketOwnership(ctx, rec.ID, ticketCleanup)
			case "failed release":
				o, _, e := st.GetTrackerIntakeOwnership(ctx, rec.ID)
				if e != nil {
					t.Fatal(e)
				}
				r := o.Recovery
				r.CompletedOwners = []domain.TrackerIntakeStoppedOwner{{HandleID: "row-runtime", LaunchID: "row-launch"}}
				err = st.RecordFailedTrackerIntakeRelease(ctx, o, r)
			}
			if err != nil {
				t.Fatal(err)
			}
			o, _, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			if o.HoldsCapacity() || !o.Recovery.CapacityReleased || bytes.Contains([]byte(o.RecoveryState), []byte("stopProofPending")) {
				t.Errorf("proof writer did not atomically release slot and remove retry hint: %s", o.RecoveryState)
			}
			if writer == "Chat stop" && o.Recovery.ReleasedControllerGeneration != "controller-A" {
				t.Error("confirmed stop lost exact controller projection")
			}
			if writer == "slot observation" {
				for _, owner := range o.Owners() {
					if owner.Released {
						t.Error("slot writer released retained host")
					}
				}
			}
		})
	}
}

type ticketInterruptedCommitStore struct {
	*sqlite.Store
	interrupt bool
}

func (s *ticketInterruptedCommitStore) CommitTrackerIntakeSession(ctx context.Context, id domain.SessionID, at time.Time) error {
	if s.interrupt {
		s.interrupt = false
		return errors.New("launch interrupted after possible delivery")
	}
	return s.Store.CommitTrackerIntakeSession(ctx, id, at)
}

type ticketInterruptedTracker struct{ ports.Tracker }

func (ticketInterruptedTracker) List(context.Context, domain.TrackerRepo, domain.ListFilter) ([]domain.Issue, error) {
	var issues []domain.Issue
	for _, native := range []string{"acme/mer#1", "acme/mer#1", "acme/mer#2", "acme/mer#2", "acme/mer#3"} {
		issues = append(issues, domain.Issue{ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: native}, State: domain.IssueOpen, Assignees: []string{"alice"}})
	}
	return issues, nil
}

func TestTicketInterruptedLaunchExitAdmitsWaitingTicket(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st := sqlitetest.MustOpenAt(t, dir)
	limits := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
	project := domain.ProjectRecord{ID: "mer", Path: dir, RepoOriginURL: "https://github.com/acme/mer.git", Config: testRoleAgents()}
	project.Config.TrackerIntake = domain.TrackerIntakeConfig{Enabled: true, Assignee: "alice", Limits: limits}
	if err := st.UpsertProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	wrapped := &ticketInterruptedCommitStore{Store: st, interrupt: true}
	rt := &fakeRuntime{createIDs: []string{"first-host", "waiting-host"}}
	ws := &fakeWorkspace{path: t.TempDir()}
	sentinel := filepath.Join(ws.path, "original-work")
	if err := os.WriteFile(sentinel, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	waitingWorkspace := t.TempDir()
	lcm := lifecycle.New(st, nil)
	m := New(Deps{Store: wrapped, Runtime: rt, Workspace: ws, Agents: fakeAgents{}, Messenger: &fakeMessenger{}, Lifecycle: lcm, DataDir: dir,
		LookPath: func(string) (string, error) { return "/bin/true", nil }})
	lcm.SetSessionOperationGate(m)
	if err := m.PrepareTrackerIntake(ctx); err != nil {
		t.Fatal(err)
	}
	_, _, _, err := m.Spawn(ctx, ports.SpawnConfig{ProjectID: "mer", IssueID: "github:acme/mer#1", Kind: domain.KindWorker,
		Harness: domain.HarnessFake, RequestedMode: domain.SessionModeTUI, Branch: "ao/first/root", Prompt: "original task", TrackerIntakeLimits: &limits})
	if err == nil || !bytes.Contains([]byte(err.Error()), []byte("launch interrupted after possible delivery")) {
		t.Fatalf("launch did not reach the interrupted commit: %v", err)
	}
	claims, err := st.ListPendingTrackerIntakeClaims(ctx)
	if err != nil || len(claims) != 1 || !claims[0].Recovery.DeliveryPossible || !claims[0].RecordedAt.After(m.startupTrackerIntakeCutoff) {
		t.Fatalf("same-process possible delivery not retained after cutoff: %+v err=%v", claims, err)
	}
	first, found, err := st.GetSession(ctx, claims[0].SessionID)
	if err != nil || !found || first.Metadata.RuntimeHandleID != "first-host" || rt.created != 1 {
		t.Fatalf("interrupted launch did not publish its runtime: %+v found=%t creates=%d err=%v", first, found, rt.created, err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "ao.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	assertClaim := func(state string, released bool) domain.TrackerIntakeRecoveryReservation {
		t.Helper()
		var actual, raw string
		if err := db.QueryRowContext(ctx, "SELECT state, recovery_state FROM tracker_intake_handled WHERE session_id=?", first.ID).Scan(&actual, &raw); err != nil {
			t.Fatal(err)
		}
		var recovery domain.TrackerIntakeRecoveryReservation
		if err := json.Unmarshal([]byte(raw), &recovery); err != nil {
			t.Fatal(err)
		}
		if actual != state || recovery.CapacityReleased != released || !recovery.DeliveryPossible || recovery.CleanupConfirmed {
			t.Fatalf("claim state=%s recovery=%s, want %s released=%t with retained workspace", actual, raw, state, released)
		}
		return recovery
	}
	assertClaim("pending", false)
	var attempts []domain.IssueID
	spawn := ticketHealthSpawner(func(ctx context.Context, cfg ports.SpawnConfig) (domain.Session, int, int, error) {
		attempts = append(attempts, cfg.IssueID)
		cfg.Harness, cfg.RequestedMode, cfg.Branch = domain.HarnessFake, domain.SessionModeTUI, "ao/waiting/root"
		ws.path = waitingWorkspace
		rec, promptBytes, systemBytes, err := m.Spawn(ctx, cfg)
		return domain.Session{SessionRecord: rec}, promptBytes, systemBytes, err
	})
	watcher := trackerintake.New(trackerintake.SingleTrackerResolver{Adapter: ticketInterruptedTracker{}}, st, spawn, trackerintake.Config{Logger: m.logger, BeforePoll: m.PrepareTrackerIntake})
	for range 2 {
		if err := watcher.Poll(ctx); err != nil {
			t.Fatal(err)
		}
	}
	seed := domain.SessionRecord{ProjectID: "mer", IssueID: "github:acme/mer#2", Kind: domain.KindWorker, Harness: domain.HarnessFake, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if _, err := st.CreateTrackerIntakeSession(ctx, seed, limits); !errors.Is(err, ports.ErrAutomatedSessionCapacity) || len(attempts) != 0 {
		t.Fatalf("waiting ticket was not blocked by watcher and transaction: attempts=%v err=%v", attempts, err)
	}
	t.Log("before: pending claim holds limit-one watcher and transactional admission after possible delivery")
	rt.exitedLaunches = map[string]bool{first.Metadata.RuntimeLaunchID: true}
	rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactExited}
	signal := ports.ActivitySignal{Valid: true, State: domain.ActivityExited, Event: "process-exited", LaunchID: first.Metadata.RuntimeLaunchID}
	for range 2 {
		if err := lcm.ApplyActivitySignal(ctx, first.ID, signal); err != nil {
			t.Fatal(err)
		}
	}
	recovery := assertClaim("pending", true)
	if len(recovery.StoppedAgents) != 1 || len(recovery.CompletedOwners) != 0 || !recovery.HasStoppedAgent("first-host", first.Metadata.RuntimeLaunchID, "") || recovery.HasStoppedOwner("first-host", first.Metadata.RuntimeLaunchID, "") {
		t.Fatalf("agent stop was confused with completed resource proof: %+v", recovery)
	}
	for range 3 {
		if err := watcher.Poll(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(attempts, []domain.IssueID{"github:acme/mer#2"}) || rt.created != 2 || rt.destroyed != 0 || ws.destroyed != 0 || !rt.aliveByHandle["first-host"] {
		t.Fatalf("waiting ticket did not start exactly once with original resources retained: attempts=%v creates=%d runtime destroys=%d workspace destroys=%d", attempts, rt.created, rt.destroyed, ws.destroyed)
	}
	if _, err := st.CreateTrackerIntakeSession(ctx, seed, limits); !errors.Is(err, ports.ErrTrackerIntakeHandled) {
		t.Fatalf("waiting ticket duplicate admitted: %v", err)
	}
	seed.IssueID = first.IssueID
	if _, err := st.CreateTrackerIntakeSession(ctx, seed, limits); !errors.Is(err, ports.ErrTrackerIntakeActive) {
		t.Fatalf("original task lost replay protection: %v", err)
	}
	for _, action := range []ticketOwnershipAction{ticketCleanup, ticketRelaunch} {
		if _, _, err := m.checkTicketOwnership(ctx, first.ID, action); !errors.Is(err, ports.ErrRuntimeProbeInconclusive) {
			t.Fatalf("agent stop cleared retained host on action %d: %v", action, err)
		}
	}
	reserved, err := m.ticketWorkspaceReserved(ctx, "mer", first.Metadata.WorkspacePath, "another-session")
	if err != nil || !reserved {
		t.Fatalf("agent stop lost workspace reservation: reserved=%t err=%v", reserved, err)
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "keep" {
		t.Fatalf("agent stop changed original work: data=%q err=%v", data, err)
	}
	t.Log("after: original remains pending with stopped-agent proof only; waiting ticket admitted once without restart or replay")
}

func TestTicketInterruptedExitRequiresEveryExactOwner(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, condition := range []string{"all exited", "all absent", "live candidate", "launching candidate", "launching current state signal", "completed row reserved launching", "unknown candidate", "replacement candidate", "missing launch", "partial teardown", "unproved controller", "stale event", "missing event identity", "untrusted row flag", "released row flag", "mutation", "successful launch", "unrelated session"} {
			t.Run(state+"/"+condition, func(t *testing.T) {
				ctx := context.Background()
				m, st, db, rec, rt, ws := ticketOwnershipFixture(t, "pending", "live", "matching")
				limits := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
				r, _, err := st.GetPendingTrackerIntakeRecovery(ctx, rec.ID)
				if err != nil {
					t.Fatal(err)
				}
				r.DeliveryPossible, r.RuntimeHandleIDs = true, []string{"row-runtime", "candidate-runtime"}
				rt.aliveByHandle = map[string]bool{"row-runtime": true, "candidate-runtime": true}
				rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactExited}
				rt.fencedResults = map[string]ports.FencedProbeResult{}
				signal := ports.ActivitySignal{Valid: true, State: domain.ActivityExited, Event: "process-failed", LaunchID: rec.Metadata.RuntimeLaunchID}
				switch condition {
				case "all absent":
					rt.aliveByHandle = map[string]bool{}
					rt.fencedResult.Reason = ports.FencedReasonExactAbsent
				case "live candidate":
					rt.fencedResults["candidate-runtime"] = ports.FencedProbeResult{Liveness: ports.FencedAlive, Reason: ports.FencedReasonExactMatch}
				case "launching candidate":
					rt.fencedResults["candidate-runtime"] = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}
				case "launching current state signal":
					signal.Event = "liveness-probe"
					rt.fencedResults["row-runtime"] = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}
				case "completed row reserved launching":
					r.CompletedOwners = []domain.TrackerIntakeStoppedOwner{{HandleID: "row-runtime", LaunchID: "row-launch"}}
					r.RuntimeLaunchID, r.RuntimeHandleIDs = "reserved-launch", []string{"candidate-runtime"}
					rt.aliveByHandle["row-runtime"] = false
					rt.fencedResults["candidate-runtime"] = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}
				case "unknown candidate":
					rt.fencedResults["candidate-runtime"] = ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed}
				case "replacement candidate":
					rt.fencedResults["candidate-runtime"] = ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonGenerationMismatch}
				case "missing launch":
					r.RuntimeLaunchID = ""
				case "partial teardown":
					r.RuntimeTeardownHandleID, r.RuntimeTeardownLaunchID = "teardown-runtime", "other-launch"
					rt.fencedResults["teardown-runtime"] = ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed}
				case "unproved controller":
					r.ControllerPossible, r.ControllerGeneration = true, "controller-generation"
				case "stale event":
					signal.LaunchID = "old-launch"
				case "missing event identity":
					signal.LaunchID = ""
				case "untrusted row flag":
					signal.Event = "liveness-probe"
					rt.fencedResults["candidate-runtime"] = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}
				case "released row flag":
					rec.Activity.State = domain.ActivityExited
					rec.Metadata.RuntimeReleasedLaunchID = rec.Metadata.RuntimeLaunchID
					if err := st.UpdateSession(ctx, rec); err != nil {
						t.Fatal(err)
					}
					rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed}
				case "mutation":
					if err := m.beginAgentOperation(ctx, rec.ID, agentOperationResume); err != nil {
						t.Fatal(err)
					}
					defer m.endAgentOperation(rec.ID, agentOperationResume)
				}
				if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, r); err != nil {
					t.Fatal(err)
				}
				if state == "failed" {
					if err := st.FailTrackerIntakeSession(ctx, rec.ID, time.Now()); err != nil {
						t.Fatal(err)
					}
				}
				if condition == "successful launch" {
					if _, err := db.ExecContext(ctx, "UPDATE tracker_intake_handled SET state='handled', recovery_state=json_remove(recovery_state,'$.failed') WHERE session_id=?", rec.ID); err != nil {
						t.Fatal(err)
					}
				}
				lcm := lifecycle.New(st, nil)
				m.lcm = lcm
				lcm.SetSessionOperationGate(m)
				target := rec.ID
				if condition == "unrelated session" {
					ordinary, err := st.CreateSession(ctx, domain.SessionRecord{ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessFake,
						Metadata: domain.SessionMetadata{RuntimeHandleID: "ordinary-host", RuntimeLaunchID: "ordinary-launch"}, CreatedAt: time.Now(), UpdatedAt: time.Now()})
					if err != nil {
						t.Fatal(err)
					}
					target, signal.LaunchID = ordinary.ID, "ordinary-launch"
				}
				project, _, err := st.GetProject(ctx, "mer")
				if err != nil {
					t.Fatal(err)
				}
				project.RepoOriginURL = "https://github.com/acme/mer.git"
				project.Config.TrackerIntake = domain.TrackerIntakeConfig{Enabled: true, Assignee: "alice", Limits: limits}
				if err := st.UpsertProject(ctx, project); err != nil {
					t.Fatal(err)
				}
				attempts := 0
				spawn := ticketHealthSpawner(func(ctx context.Context, cfg ports.SpawnConfig) (domain.Session, int, int, error) {
					attempts++
					next, err := st.CreateTrackerIntakeSession(ctx, domain.SessionRecord{ProjectID: "mer", IssueID: cfg.IssueID, Kind: domain.KindWorker, Harness: domain.HarnessFake, CreatedAt: time.Now(), UpdatedAt: time.Now()}, limits)
					return domain.Session{SessionRecord: next}, 0, 0, err
				})
				watcher := trackerintake.New(trackerintake.SingleTrackerResolver{Adapter: ticketInterruptedTracker{}}, st, spawn, trackerintake.Config{Logger: m.logger})
				if err := watcher.Poll(ctx); err != nil || attempts != 0 {
					t.Fatalf("watcher did not hold unresolved claim: attempts=%d err=%v", attempts, err)
				}
				for range 2 {
					if err := lcm.ApplyActivitySignal(ctx, target, signal); err != nil {
						t.Fatal(err)
					}
				}
				if condition == "launching current state signal" {
					current, found, err := st.GetSession(ctx, rec.ID)
					if err != nil || !found || current.Activity.State != domain.ActivityExited {
						t.Fatalf("launching-state control never accepted its non-child-exit signal: %+v found=%t err=%v", current, found, err)
					}
				}
				for range 2 {
					if err := watcher.Poll(ctx); err != nil {
						t.Fatal(err)
					}
				}
				var claimState, raw string
				if err := db.QueryRowContext(ctx, "SELECT state, recovery_state FROM tracker_intake_handled WHERE session_id=?", rec.ID).Scan(&claimState, &raw); err != nil {
					t.Fatal(err)
				}
				var proof domain.TrackerIntakeRecoveryReservation
				if err := json.Unmarshal([]byte(raw), &proof); err != nil {
					t.Fatal(err)
				}
				released := condition == "all exited" || condition == "all absent"
				wantAttempts := 0
				wantState := state
				if state == "failed" || condition == "successful launch" {
					wantState = "handled"
				}
				if released {
					wantAttempts = 1
				}
				if attempts != wantAttempts || claimState != wantState || proof.CapacityReleased != released || proof.CleanupConfirmed {
					t.Fatalf("exact-owner admission: attempts=%d state=%s recovery=%s, want attempts=%d state=%s released=%t", attempts, claimState, raw, wantAttempts, wantState, released)
				}
				if condition == "all exited" && (len(proof.StoppedAgents) != 2 || len(proof.CompletedOwners) != 0) {
					t.Fatalf("retained hosts gained resource proof: %+v", proof)
				}
				if condition == "all absent" && (len(proof.CompletedOwners) != 2 || len(proof.StoppedAgents) != 0) {
					t.Fatalf("independent host absence lost completed-resource proof: %+v", proof)
				}
				if condition == "completed row reserved launching" && (len(proof.CompletedOwners) != 1 || !proof.HasStoppedOwner("row-runtime", "row-launch", "") || len(proof.StoppedAgents) != 0) {
					t.Fatalf("old row exit changed the launching replacement's proof: %+v", proof)
				}
				if released {
					reserved, err := m.ticketWorkspaceReserved(ctx, "mer", rec.Metadata.WorkspacePath, "another-session")
					if err != nil || !reserved || (state == "failed") != (proof.Failed != "") {
						t.Fatalf("capacity release changed disposition or workspace reservation: state=%s reserved=%t failed=%q err=%v", claimState, reserved, proof.Failed, err)
					}
				}
				seed := domain.SessionRecord{ProjectID: "mer", IssueID: "github:acme/mer#99", Kind: domain.KindWorker, Harness: domain.HarnessFake, CreatedAt: time.Now(), UpdatedAt: time.Now()}
				if _, err := st.CreateTrackerIntakeSession(ctx, seed, limits); !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
					t.Fatalf("limit-one transaction admitted an extra ticket: %v", err)
				}
				if rt.created != 0 || rt.destroyed != 0 || ws.destroyed != 0 {
					t.Fatal("stop observation mutated runtime or workspace")
				}
				if (condition == "successful launch" || condition == "unrelated session") && len(rt.fencedRefs) != 0 {
					t.Fatal("ordinary exit performed ticket recovery probes")
				}
			})
		}
	}
}

type ticketExitWriteFailureStore struct {
	Store
	mu       sync.Mutex
	fail     bool
	readFail bool
	reads    int
}

func (s *ticketExitWriteFailureStore) GetTrackerIntakeOwnership(ctx context.Context, id domain.SessionID) (domain.TrackerIntakeOwnership, bool, error) {
	s.mu.Lock()
	s.reads++
	fail := s.readFail
	s.mu.Unlock()
	if fail {
		return domain.TrackerIntakeOwnership{}, false, errors.New("ownership read unavailable")
	}
	return s.Store.GetTrackerIntakeOwnership(ctx, id)
}

func TestTicketExitRetainsProofAcrossWriteFailure(t *testing.T) {
	ctx := context.Background()
	m, st, _, rec, base, _ := ticketOwnershipFixture(t, "pending", "live", "matching")
	store := &ticketExitWriteFailureStore{Store: st, fail: true}
	m.store = store
	rt := &ticketReporterRuntime{fakeRuntime: base, hostAlive: true, proof: ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}}
	m.runtime = rt
	lcm := lifecycle.New(st, nil)
	lcm.SetSessionOperationGate(m)
	if err := lcm.ApplyActivitySignal(ctx, rec.ID, ports.ActivitySignal{Valid: true, State: domain.ActivityExited, Event: "process-exited", LaunchID: "row-launch"}); err == nil {
		t.Fatal("expected failed proof write")
	}
	rt.mu.Lock()
	rt.proof = ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonIdentityMissing}
	rt.mu.Unlock()
	store.mu.Lock()
	store.fail = false
	store.mu.Unlock()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		o, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
		if err != nil || !found {
			t.Fatalf("ownership: found=%t err=%v", found, err)
		}
		if !o.HoldsCapacity() && o.Recovery.HasStoppedAgent("row-runtime", "row-launch", "") {
			return
		}
	}
	t.Fatal("exact stop evidence was lost after the write failed")
}

func TestTicketExitRetriesPastExtendedStoreOutage(t *testing.T) {
	ctx := context.Background()
	m, st, _, rec, base, _ := ticketOwnershipFixture(t, "pending", "live", "matching")
	store := &ticketExitWriteFailureStore{Store: st, readFail: true}
	m.store = store
	m.runtime = &ticketReporterRuntime{fakeRuntime: base, hostAlive: true, proof: ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactExited}}
	lcm := lifecycle.New(st, nil)
	lcm.SetSessionOperationGate(m)
	if err := lcm.ApplyActivitySignal(ctx, rec.ID, ports.ActivitySignal{Valid: true, State: domain.ActivityExited, Event: "process-exited", LaunchID: "row-launch"}); err == nil {
		t.Fatal("expected failed ownership read")
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		store.mu.Lock()
		reads := store.reads
		if reads >= 7 {
			store.readFail = false
		}
		store.mu.Unlock()
		if reads >= 7 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("six delayed checks did not finish")
		}
	}
	for deadline := time.Now().Add(6 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		o, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
		if err != nil || !found {
			t.Fatalf("ownership: found=%t err=%v", found, err)
		}
		if !o.HoldsCapacity() {
			return
		}
	}
	t.Fatal("capacity remained held after store recovered beyond six retries")
}

func TestTicketExitRetainsEachOwnerUntilAllStop(t *testing.T) {
	ctx := context.Background()
	m, st, _, rec, base, ws := ticketOwnershipFixture(t, "pending", "live", "matching")
	r, _, err := st.GetPendingTrackerIntakeRecovery(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	r.RuntimeHandleIDs = []string{"row-runtime", "candidate-runtime"}
	if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, r); err != nil {
		t.Fatal(err)
	}
	rt := &ticketReporterRuntime{fakeRuntime: base, hostAlive: true, proofs: map[string]ports.FencedProbeResult{
		"row-runtime":       {Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent},
		"candidate-runtime": {Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed},
	}}
	m.runtime = rt
	lcm := lifecycle.New(st, nil)
	lcm.SetSessionOperationGate(m)
	project, _, err := st.GetProject(ctx, "mer")
	if err != nil {
		t.Fatal(err)
	}
	limits := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
	project.RepoOriginURL = "https://github.com/acme/mer.git"
	project.Config.TrackerIntake = domain.TrackerIntakeConfig{Enabled: true, Assignee: "alice", Limits: limits}
	if err := st.UpsertProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	attempts := 0
	spawn := ticketHealthSpawner(func(ctx context.Context, cfg ports.SpawnConfig) (domain.Session, int, int, error) {
		attempts++
		next, err := st.CreateTrackerIntakeSession(ctx, domain.SessionRecord{ProjectID: "mer", IssueID: cfg.IssueID, Kind: domain.KindWorker, Harness: domain.HarnessFake, CreatedAt: time.Now(), UpdatedAt: time.Now()}, limits)
		return domain.Session{SessionRecord: next}, 0, 0, err
	})
	watcher := trackerintake.New(trackerintake.SingleTrackerResolver{Adapter: ticketInterruptedTracker{}}, st, spawn, trackerintake.Config{Logger: m.logger})
	signal := ports.ActivitySignal{Valid: true, State: domain.ActivityExited, Event: "process-exited", LaunchID: "row-launch"}
	if err := lcm.ApplyActivitySignal(ctx, rec.ID, signal); err != nil {
		t.Fatal(err)
	}
	if err := watcher.Poll(ctx); err != nil || attempts != 0 {
		t.Fatalf("unresolved owner admitted: %d %v", attempts, err)
	}
	seed := domain.SessionRecord{ProjectID: "mer", IssueID: "github:acme/mer#2", Kind: domain.KindWorker, Harness: domain.HarnessFake, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if _, err := st.CreateTrackerIntakeSession(ctx, seed, limits); !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
		t.Fatalf("transaction admitted unresolved owner: %v", err)
	}
	rt.mu.Lock()
	rt.proofs["row-runtime"] = ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonIdentityMissing}
	rt.proofs["candidate-runtime"] = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactExited}
	rt.mu.Unlock()
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		o, _, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !o.HoldsCapacity() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("partial observation was lost: %+v", o)
		}
	}
	for range 3 {
		if err := watcher.Poll(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if attempts != 1 || base.destroyed != 0 || ws.destroyed != 0 {
		t.Fatalf("waiting task or resources: attempts=%d runtime=%d workspace=%d", attempts, base.destroyed, ws.destroyed)
	}
	reserved, err := m.ticketWorkspaceReserved(ctx, "mer", rec.Metadata.WorkspacePath, "other")
	if err != nil || !reserved {
		t.Fatalf("workspace reservation lost: %t %v", reserved, err)
	}
	if err := lcm.ApplyActivitySignal(ctx, rec.ID, signal); err != nil {
		t.Fatal(err)
	}
}

func TestTicketExitUnobservedOrReplacedOwnerKeepsCapacity(t *testing.T) {
	for _, scenario := range []string{"busy first observation", "reservation replacement"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			m, st, _, rec, base, _ := ticketOwnershipFixture(t, "pending", "live", "matching")
			store := &ticketExitWriteFailureStore{Store: st, fail: scenario == "reservation replacement"}
			m.store = store
			rt := &ticketReporterRuntime{fakeRuntime: base, hostAlive: true, proof: ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}}
			m.runtime = rt
			lcm := lifecycle.New(st, nil)
			lcm.SetSessionOperationGate(m)
			if scenario == "busy first observation" {
				if err := m.beginAgentOperation(ctx, rec.ID, agentOperationResume); err != nil {
					t.Fatal(err)
				}
			}
			err := lcm.ApplyActivitySignal(ctx, rec.ID, ports.ActivitySignal{Valid: true, State: domain.ActivityExited, Event: "process-exited", LaunchID: "row-launch"})
			if (err != nil) != (scenario == "reservation replacement") {
				t.Fatalf("exit: %v", err)
			}
			rt.mu.Lock()
			rt.proof = ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonIdentityMissing}
			rt.mu.Unlock()
			if scenario == "busy first observation" {
				m.endAgentOperation(rec.ID, agentOperationResume)
			} else {
				r, _, err := st.GetPendingTrackerIntakeRecovery(ctx, rec.ID)
				if err != nil {
					t.Fatal(err)
				}
				r.RuntimeHandleIDs = []string{"replacement-host"}
				r.RuntimeLaunchID = "replacement-launch"
				if err := st.ReserveTrackerIntakeRecovery(ctx, rec.ID, r); err != nil {
					t.Fatal(err)
				}
				store.mu.Lock()
				store.fail = false
				store.mu.Unlock()
			}
			time.Sleep(500 * time.Millisecond)
			o, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
			if err != nil || !found || !o.HoldsCapacity() || len(o.Recovery.StoppedAgents) != 0 || len(o.Recovery.CompletedOwners) != 0 {
				t.Fatalf("unproved owner released: %+v found=%t err=%v", o, found, err)
			}
		})
	}
}

func (s *ticketExitWriteFailureStore) RecordTrackerIntakeOwnerProofs(ctx context.Context, owner domain.TrackerIntakeOwnership, proof domain.TrackerIntakeRecoveryReservation) error {
	s.mu.Lock()
	fail := s.fail
	s.mu.Unlock()
	if fail {
		return errors.New("stop proof write unavailable")
	}
	return s.Store.RecordTrackerIntakeOwnerProofs(ctx, owner, proof)
}

func TestTicketInterruptedExitRetriesAcceptedSameState(t *testing.T) {
	for _, state := range []string{"pending", "failed"} {
		for _, obstacle := range []string{"unknown probe", "failed ledger write", "active operation"} {
			t.Run(state+"/"+obstacle, func(t *testing.T) {
				ctx := context.Background()
				m, st, _, rec, rt, _ := ticketOwnershipFixture(t, state, "live", "matching")
				lcm := lifecycle.New(st, nil)
				lcm.SetSessionOperationGate(m)
				wrapped := &ticketExitWriteFailureStore{Store: st, fail: obstacle == "failed ledger write"}
				m.store = wrapped
				observedRuntime := &ticketReporterRuntime{fakeRuntime: rt, hostAlive: true, proof: ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactExited}}
				m.runtime = observedRuntime
				if obstacle == "unknown probe" {
					observedRuntime.proof = ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonProbeFailed}
				}
				if obstacle == "active operation" {
					if err := m.beginAgentOperation(ctx, rec.ID, agentOperationResume); err != nil {
						t.Fatal(err)
					}
				}
				signal := ports.ActivitySignal{Valid: true, State: domain.ActivityExited, Event: "process-exited", LaunchID: "row-launch"}
				err := lcm.ApplyActivitySignal(ctx, rec.ID, signal)
				if (err != nil) != (obstacle == "failed ledger write") {
					t.Fatalf("first exit event: %v", err)
				}
				before, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
				if err != nil || !found || !before.HoldsCapacity() || before.Recovery.CapacityReleased || before.Session.Activity.State != domain.ActivityExited {
					t.Fatalf("inconclusive exit freed capacity: %+v found=%t err=%v", before, found, err)
				}
				limits := domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}
				seed := domain.SessionRecord{ProjectID: "mer", IssueID: "github:acme/mer#2", Kind: domain.KindWorker, Harness: domain.HarnessFake, CreatedAt: time.Now(), UpdatedAt: time.Now()}
				if _, err := st.CreateTrackerIntakeSession(ctx, seed, limits); !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
					t.Fatalf("inconclusive exit admitted waiting ticket: %v", err)
				}
				wrapped.mu.Lock()
				wrapped.fail = false
				wrapped.mu.Unlock()
				observedRuntime.mu.Lock()
				observedRuntime.proof = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactExited}
				observedRuntime.mu.Unlock()
				if obstacle == "active operation" {
					m.endAgentOperation(rec.ID, agentOperationResume)
				}
				var after domain.TrackerIntakeOwnership
				for deadline := time.Now().Add(2 * time.Second); ; {
					after, _, err = st.GetTrackerIntakeOwnership(ctx, rec.ID)
					if err != nil || !after.HoldsCapacity() || time.Now().After(deadline) {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
				if err != nil || after.HoldsCapacity() || !after.Recovery.CapacityReleased || before.Pending != after.Pending || before.Recovery.Failed != after.Recovery.Failed || len(after.Recovery.StoppedAgents) != 1 || len(after.Recovery.CompletedOwners) != 0 {
					t.Fatalf("same-state retry lost capacity or disposition: %+v err=%v", after, err)
				}
				if err := lcm.ApplyActivitySignal(ctx, rec.ID, signal); err != nil {
					t.Fatal(err)
				}
				repeated, _, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
				if err != nil || !reflect.DeepEqual(after, repeated) {
					t.Fatalf("duplicate exit changed durable ownership: before=%+v after=%+v err=%v", after, repeated, err)
				}
				if _, err := st.CreateTrackerIntakeSession(ctx, seed, limits); err != nil {
					t.Fatalf("same-state retry did not free waiting ticket: %v", err)
				}
			})
		}
	}
}

func TestTicketInterruptedExitRejectsReplacementRace(t *testing.T) {
	for _, boundary := range []string{"during probe", "row after write", "reservation after write"} {
		t.Run(boundary, func(t *testing.T) {
			ctx := context.Background()
			m, st, _, rec, rt, ws := ticketOwnershipFixture(t, "pending", "live", "matching")
			lcm := lifecycle.New(st, nil)
			lcm.SetSessionOperationGate(m)
			rt.aliveByHandle = map[string]bool{"row-runtime": true, "replacement-host": true}
			rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactExited}
			rt.fencedResults = map[string]ports.FencedProbeResult{"replacement-host": {Liveness: ports.FencedAlive, Reason: ports.FencedReasonExactMatch}}
			if boundary == "during probe" {
				rt.onFencedProbe = func(ports.FencedRuntimeRef, ports.FencedProbeResult) {
					rt.onFencedProbe = nil
					current, found, err := st.GetSession(ctx, rec.ID)
					if err != nil || !found {
						t.Fatalf("replacement reload: found=%t err=%v", found, err)
					}
					current.Metadata.RuntimeHandleID, current.Metadata.RuntimeLaunchID = "replacement-host", "replacement-launch"
					if err := st.UpdateSession(ctx, current); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				replacement := "row"
				if boundary == "reservation after write" {
					replacement = "reservation"
				}
				m.store = &ticketProofSwapStore{Store: st, replacement: replacement}
			}
			signal := ports.ActivitySignal{Valid: true, State: domain.ActivityExited, Event: "process-exited", LaunchID: "row-launch"}
			if err := lcm.ApplyActivitySignal(ctx, rec.ID, signal); err == nil {
				t.Fatal("replacement during proof was accepted")
			}
			if err := lcm.ApplyActivitySignal(ctx, rec.ID, signal); err != nil {
				t.Fatal(err)
			}
			owner, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
			if err != nil || !found || !owner.Pending || !owner.HoldsCapacity() || owner.Recovery.Failed != "" {
				t.Fatalf("replacement lost capacity or disposition: %+v found=%t err=%v", owner, found, err)
			}
			if boundary == "during probe" && len(owner.Recovery.StoppedAgents) != 0 {
				t.Fatal("guarded write persisted stale stop proof")
			}
			seed := domain.SessionRecord{ProjectID: "mer", IssueID: "github:acme/mer#2", Kind: domain.KindWorker, Harness: domain.HarnessFake, CreatedAt: time.Now(), UpdatedAt: time.Now()}
			if _, err := st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}); !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
				t.Fatalf("replacement admitted waiting ticket: %v", err)
			}
			if rt.created != 0 || rt.destroyed != 0 || ws.destroyed != 0 {
				t.Fatal("replacement observation changed resources")
			}
		})
	}
}

func TestTicketInterruptedExitIsReentrantDuringExplicitStop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m, st, _, rec, rt, ws := ticketOwnershipFixture(t, "pending", "live", "matching")
	lcm := lifecycle.New(st, nil)
	m.lcm = lcm
	lcm.SetSessionOperationGate(m)
	rt.aliveByHandle = map[string]bool{"row-runtime": true}
	rt.fencedResult = ports.FencedProbeResult{Liveness: ports.FencedAlive, Reason: ports.FencedReasonExactMatch}
	rt.onDestroy = func(_ int, _ ports.RuntimeHandle) {
		if err := lcm.ApplyActivitySignal(ctx, rec.ID, ports.ActivitySignal{Valid: true, State: domain.ActivityExited, Event: "process-exited", LaunchID: "row-launch"}); err != nil {
			t.Error(err)
		}
	}
	if _, err := m.ExitAgent(ctx, rec.ID); err != nil {
		t.Fatal(err)
	}
	o, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
	if err != nil || !found || !o.Pending || o.HoldsCapacity() || !o.Recovery.HasStoppedOwner("row-runtime", "row-launch", "") || len(o.Recovery.StoppedAgents) != 0 || rt.destroyed != 1 || ws.destroyed != 0 {
		t.Fatalf("explicit resource stop changed event or cleanup semantics: %+v found=%t destroys=%d/%d err=%v", o, found, rt.destroyed, ws.destroyed, err)
	}
}

type ticketReporterRuntime struct {
	*fakeRuntime
	mu             sync.Mutex
	proof          ports.FencedProbeResult
	proofs         map[string]ports.FencedProbeResult
	hostAlive      bool
	reportReturned <-chan struct{}
	probes         []ports.FencedRuntimeRef
}

func (r *ticketReporterRuntime) ProbeFencedRuntime(_ context.Context, ref ports.FencedRuntimeRef) ports.FencedProbeResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.probes = append(r.probes, ref)
	if p, ok := r.proofs[ref.Handle.ID]; ok {
		return p
	}
	if r.reportReturned != nil {
		select {
		case <-r.reportReturned:
			return ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactExited}
		default:
			return ports.FencedProbeResult{Liveness: ports.FencedAlive, Reason: ports.FencedReasonExactMatch}
		}
	}
	return r.proof
}

func (r *ticketReporterRuntime) IsAlive(context.Context, ports.RuntimeHandle) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hostAlive, nil
}

func TestTicketInterruptedSingleReporterExitFreesCapacity(t *testing.T) {
	for _, runtime := range []string{"tmux child absent", "pty supervisor awaiting response"} {
		t.Run(runtime, func(t *testing.T) {
			ctx := context.Background()
			m, st, _, rec, base, _ := ticketOwnershipFixture(t, "pending", "live", "matching")
			lcm := lifecycle.New(st, nil)
			lcm.SetSessionOperationGate(m)
			rt := &ticketReporterRuntime{fakeRuntime: base, hostAlive: true, proof: ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactAbsent}}
			returned := make(chan struct{})
			if runtime == "pty supervisor awaiting response" {
				rt.reportReturned = returned
			}
			m.runtime = rt
			if err := lcm.ApplyActivitySignal(ctx, rec.ID, ports.ActivitySignal{Valid: true, State: domain.ActivityExited, Event: "process-exited", LaunchID: "row-launch"}); err != nil {
				t.Fatal(err)
			}
			if runtime == "pty supervisor awaiting response" {
				o, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
				if err != nil || !found || !o.HoldsCapacity() {
					t.Fatalf("report returned before supervisor exit with invalid ownership: %+v found=%t err=%v", o, found, err)
				}
			} else {
				o, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
				if err != nil || !found || o.HoldsCapacity() {
					t.Fatalf("tmux exit did not capture exact child proof before reporter returned: %+v found=%t err=%v", o, found, err)
				}
				rt.mu.Lock()
				rt.proof = ports.FencedProbeResult{Liveness: ports.FencedUnknown, Reason: ports.FencedReasonIdentityMissing}
				rt.mu.Unlock()
			}
			close(returned)
			var owner domain.TrackerIntakeOwnership
			for deadline := time.Now().Add(2 * time.Second); ; {
				var err error
				owner, _, err = st.GetTrackerIntakeOwnership(ctx, rec.ID)
				if err != nil {
					t.Fatal(err)
				}
				if !owner.HoldsCapacity() {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("one reporter event did not release stopped agent capacity: %+v", owner)
				}
				time.Sleep(10 * time.Millisecond)
			}
			if !owner.Pending || !owner.Recovery.HasStoppedAgent("row-runtime", "row-launch", "") || len(owner.Recovery.CompletedOwners) != 0 || owner.Recovery.CleanupConfirmed {
				t.Fatalf("single report changed resource or claim ownership: %+v", owner)
			}
			reserved, err := m.ticketWorkspaceReserved(ctx, "mer", rec.Metadata.WorkspacePath, "another-session")
			if err != nil || !reserved {
				t.Fatalf("single report lost workspace reservation: %t %v", reserved, err)
			}
			seed := domain.SessionRecord{ProjectID: "mer", IssueID: "github:acme/mer#2", Kind: domain.KindWorker, Harness: domain.HarnessFake, CreatedAt: time.Now(), UpdatedAt: time.Now()}
			if _, err := st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}); err != nil {
				t.Fatalf("single report did not admit waiting ticket: %v", err)
			}
		})
	}
}

func TestTicketInterruptedExitRetryStopsAtLifecycleBoundary(t *testing.T) {
	for _, boundary := range []string{"shutdown", "replacement"} {
		t.Run(boundary, func(t *testing.T) {
			ctx := context.Background()
			m, st, _, rec, base, _ := ticketOwnershipFixture(t, "pending", "live", "matching")
			lifecycleCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			m.backgroundContext = lifecycleCtx
			lcm := lifecycle.New(st, nil)
			lcm.SetSessionOperationGate(m)
			rt := &ticketReporterRuntime{fakeRuntime: base, hostAlive: true, proof: ports.FencedProbeResult{Liveness: ports.FencedAlive, Reason: ports.FencedReasonExactMatch}}
			m.runtime = rt
			signal := ports.ActivitySignal{Valid: true, State: domain.ActivityExited, Event: "process-exited", LaunchID: "row-launch"}
			if err := lcm.ApplyActivitySignal(ctx, rec.ID, signal); err != nil {
				t.Fatal(err)
			}
			m.ticketExitRetryMu.Lock()
			run := m.ticketExitRetries[rec.ID]
			m.ticketExitRetryMu.Unlock()
			if run == nil || m.SessionMutationInProgress(rec.ID) {
				t.Fatal("retry missing or operation held across retry wait")
			}
			if boundary == "replacement" {
				current, _, err := st.GetSession(ctx, rec.ID)
				if err != nil {
					t.Fatal(err)
				}
				current.Metadata.RuntimeHandleID, current.Metadata.RuntimeLaunchID = "replacement-host", "replacement-launch"
				if err := st.UpdateSession(ctx, current); err != nil {
					t.Fatal(err)
				}
			} else {
				cancel()
			}
			rt.mu.Lock()
			rt.proof = ports.FencedProbeResult{Liveness: ports.FencedDead, Reason: ports.FencedReasonExactExited}
			rt.mu.Unlock()
			select {
			case <-run.done:
			case <-time.After(2 * time.Second):
				t.Fatal("retry did not stop at lifecycle boundary")
			}
			m.ticketExitRetryMu.Lock()
			remaining := len(m.ticketExitRetries)
			m.ticketExitRetryMu.Unlock()
			owner, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
			if err != nil || !found || !owner.Pending || !owner.HoldsCapacity() || len(owner.Recovery.StoppedAgents) != 0 || remaining != 0 {
				t.Fatalf("stale retry changed ownership or leaked: %+v found=%t remaining=%d err=%v", owner, found, remaining, err)
			}
			rt.mu.Lock()
			probes := append([]ports.FencedRuntimeRef(nil), rt.probes...)
			rt.mu.Unlock()
			if len(probes) != 1 || probes[0].Generation != "row-launch" {
				t.Fatalf("retry probed after shutdown or replacement: %+v", probes)
			}
			seed := domain.SessionRecord{ProjectID: "mer", IssueID: "github:acme/mer#2", Kind: domain.KindWorker, Harness: domain.HarnessFake, CreatedAt: time.Now(), UpdatedAt: time.Now()}
			if _, err := st.CreateTrackerIntakeSession(ctx, seed, domain.AutomatedSessionLimits{MaxConcurrent: 1, MaxStartsPerPass: 1}); !errors.Is(err, ports.ErrAutomatedSessionCapacity) {
				t.Fatalf("stale retry admitted waiting ticket: %v", err)
			}
		})
	}
}

func TestTicketInterruptedExitRetryCoalescesAndIsBounded(t *testing.T) {
	ctx := context.Background()
	m, st, _, rec, base, _ := ticketOwnershipFixture(t, "pending", "live", "matching")
	lifecycleCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	m.backgroundContext = lifecycleCtx
	lcm := lifecycle.New(st, nil)
	lcm.SetSessionOperationGate(m)
	rt := &ticketReporterRuntime{fakeRuntime: base, hostAlive: true, proof: ports.FencedProbeResult{Liveness: ports.FencedAlive, Reason: ports.FencedReasonExactMatch}}
	m.runtime = rt
	signal := ports.ActivitySignal{Valid: true, State: domain.ActivityExited, Event: "process-exited", LaunchID: "row-launch"}
	if err := lcm.ApplyActivitySignal(ctx, rec.ID, signal); err != nil {
		t.Fatal(err)
	}
	m.ticketExitRetryMu.Lock()
	run := m.ticketExitRetries[rec.ID]
	m.ticketExitRetryMu.Unlock()
	if run == nil {
		t.Fatal("live reporter did not schedule a recheck")
	}
	for range 20 {
		if err := lcm.ApplyActivitySignal(ctx, rec.ID, signal); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-run.done:
	case <-time.After(12 * time.Second):
		t.Fatal("live reporter retry was not bounded")
	}
	rt.mu.Lock()
	probes := append([]ports.FencedRuntimeRef(nil), rt.probes...)
	rt.mu.Unlock()
	if len(probes) != 7 {
		t.Fatalf("duplicates changed bounded immediate plus six rechecks: %+v", probes)
	}
	m.ticketExitRetryMu.Lock()
	remaining := len(m.ticketExitRetries)
	m.ticketExitRetryMu.Unlock()
	if remaining != 0 {
		t.Fatal("bounded retries retained an in-flight owner")
	}
	owner, found, err := st.GetTrackerIntakeOwnership(ctx, rec.ID)
	if err != nil || !found || !owner.HoldsCapacity() || len(owner.Recovery.StoppedAgents) != 0 || owner.Recovery.CapacityReleased {
		t.Fatalf("bounded live retry changed ownership: %+v found=%t err=%v", owner, found, err)
	}
}
