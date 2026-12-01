package sessionmanager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type healthCheckLauncher struct {
	recordingLauncher
	checks  []ChatStart
	err     error
	onStart func(ChatStart)
}

func (l *healthCheckLauncher) StartChat(_ context.Context, cfg ChatStart) (ChatStarted, error) {
	l.checks = append(l.checks, cfg)
	if l.onStart != nil {
		l.onStart(cfg)
	}
	return ChatStarted{}, l.err
}

func TestStartupHealthNeverLaunchesStoppedSessions(t *testing.T) {
	ctx := context.Background()
	m, st, rt, ws := newLifecycleManager()
	launcher := &healthCheckLauncher{err: ports.ErrChatHostNotRunning}
	m.chat = launcher
	st.sessions["mer-chat"] = domain.SessionRecord{
		ID: "mer-chat", ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
		Metadata: domain.SessionMetadata{WorkspacePath: "/ws/chat", Branch: "ao/chat/root", ProviderConversationID: "thread-1"},
		Activity: domain.Activity{State: domain.ActivityIdle},
	}
	st.sessions["mer-tui"] = domain.SessionRecord{
		ID: "mer-tui", ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode,
		Metadata: domain.SessionMetadata{WorkspacePath: "/ws/tui", Branch: "ao/tui/root", RuntimeHandleID: "dead"},
		Activity: domain.Activity{State: domain.ActivityIdle},
	}
	st.sessions["mer-saved"] = domain.SessionRecord{
		ID: "mer-saved", ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode, IsTerminated: true,
		Metadata: domain.SessionMetadata{WorkspacePath: "/ws/saved", Branch: "ao/saved/root", AgentSessionID: "native"},
		Activity: domain.Activity{State: domain.ActivityExited},
	}
	st.worktrees["mer-saved"] = []domain.SessionWorktreeRecord{{SessionID: "mer-saved", RepoName: domain.RootWorkspaceRepoName, State: "removed"}}
	if err := m.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if rt.created != 0 || len(ws.restoreConfigs) != 0 {
		t.Fatalf("startup launched runtime or restored workspace: runtimes=%d restores=%d", rt.created, len(ws.restoreConfigs))
	}
	if len(launcher.checks) != 1 || !launcher.checks[0].ReconnectOnly {
		t.Fatalf("startup did not enforce reconnect-only: %+v", launcher.checks)
	}
	for _, id := range []domain.SessionID{"mer-chat", "mer-tui"} {
		if st.sessions[id].Activity.State != domain.ActivityExited || st.sessions[id].IsTerminated {
			t.Fatalf("%s must stay stopped and resumable: %+v", id, st.sessions[id])
		}
	}
	if !st.sessions["mer-saved"].IsTerminated || len(st.worktrees["mer-saved"]) != 1 {
		t.Fatal("startup changed a shutdown-saved session or its restore marker")
	}
}

type viewedHealthCheckLauncher struct {
	healthCheckLauncher
	viewed domain.SessionID
}

func (l *viewedHealthCheckLauncher) OpenChats() []domain.SessionID {
	return []domain.SessionID{l.viewed}
}

func TestStartupHealthChecksOpenChatFirst(t *testing.T) {
	for _, viewed := range []domain.SessionID{"mer-a", "mer-b", "mer-c"} {
		m, st, _, _ := newLifecycleManager()
		launcher := &viewedHealthCheckLauncher{healthCheckLauncher: healthCheckLauncher{err: ports.ErrChatHostNotRunning}, viewed: viewed}
		m.chat = launcher
		m.reconcileWorkers = 1
		for _, id := range []domain.SessionID{"mer-a", "mer-b", "mer-c"} {
			rec := startupChatRecord()
			rec.ID = id
			st.sessions[id] = rec
		}
		if err := m.ReconcileBackground(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(launcher.checks) != 3 {
			t.Fatalf("checks = %d, want 3", len(launcher.checks))
		}
		if got := launcher.checks[0].SessionID; got != viewed {
			t.Fatalf("first check = %s, want the viewed chat %s", got, viewed)
		}
	}
}

type lateViewLauncher struct {
	healthCheckLauncher
	mu      sync.Mutex
	viewed  domain.SessionID
	started chan struct{}
	release chan struct{}
}

func (l *lateViewLauncher) OpenChats() []domain.SessionID {
	l.mu.Lock()
	defer l.mu.Unlock()
	return []domain.SessionID{l.viewed}
}

func (l *lateViewLauncher) StartChat(ctx context.Context, cfg ChatStart) (ChatStarted, error) {
	if len(l.checks) == 0 {
		close(l.started)
		<-l.release
	}
	return l.healthCheckLauncher.StartChat(ctx, cfg)
}

func TestStartupHealthChecksAChatOpenedMidPassNext(t *testing.T) {
	m, st, _, _ := newLifecycleManager()
	launcher := &lateViewLauncher{healthCheckLauncher: healthCheckLauncher{err: ports.ErrChatHostNotRunning},
		started: make(chan struct{}), release: make(chan struct{})}
	m.chat = launcher
	m.reconcileWorkers = 1
	for _, id := range []domain.SessionID{"mer-a", "mer-b", "mer-c", "mer-d"} {
		rec := startupChatRecord()
		rec.ID = id
		st.sessions[id] = rec
	}
	done := make(chan error, 1)
	go func() { done <- m.ReconcileBackground(context.Background()) }()
	<-launcher.started
	launcher.mu.Lock()
	launcher.viewed = "mer-d"
	launcher.mu.Unlock()
	close(launcher.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var got []domain.SessionID
	for _, check := range launcher.checks {
		got = append(got, check.SessionID)
	}
	if want := []domain.SessionID{"mer-a", "mer-d", "mer-b", "mer-c"}; !slices.Equal(got, want) {
		t.Fatalf("checks = %v, want %v", got, want)
	}
}

func TestStartupHealthInconclusiveChatProbePreservesSession(t *testing.T) {
	m, st, rt, ws := newLifecycleManager()
	launcher := &healthCheckLauncher{err: ports.ErrChatRecoveryInconclusive}
	m.chat = launcher
	rec := domain.SessionRecord{ID: "mer-chat", ProjectID: "mer", Harness: domain.HarnessCodex, Mode: domain.SessionModeChat, Metadata: domain.SessionMetadata{WorkspacePath: "/ws/chat", Branch: "ao/chat/root", ProviderConversationID: "thread-1"}, Activity: domain.Activity{State: domain.ActivityActive}}
	st.sessions[rec.ID] = rec
	if err := m.checkSessionHealth(context.Background(), rec); !errors.Is(err, ports.ErrChatRecoveryInconclusive) {
		t.Fatalf("error=%v", err)
	}
	if st.sessions[rec.ID].Activity.State != domain.ActivityActive || rt.created != 0 || len(ws.restoreConfigs) != 0 {
		t.Fatal("uncertain probe changed activity or launched resources")
	}
}

func TestStartupHealthUnavailableRuntimeProbePreservesSession(t *testing.T) {
	m, st, rt, ws := newLifecycleManager()
	rt.aliveErr = ports.ErrRuntimeUnavailable
	rec := domain.SessionRecord{
		ID: "mer-tui", ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode,
		Metadata: domain.SessionMetadata{WorkspacePath: "/ws/tui", Branch: "ao/tui/root", RuntimeHandleID: "tmux-1"},
		Activity: domain.Activity{State: domain.ActivityActive},
	}
	st.sessions[rec.ID] = rec

	err := m.checkSessionHealth(context.Background(), rec)
	if !errors.Is(err, ports.ErrRuntimeUnavailable) {
		t.Fatalf("error=%v, want runtime unavailable", err)
	}
	if st.sessions[rec.ID].Activity.State != domain.ActivityActive || rt.created != 0 || len(ws.restoreConfigs) != 0 {
		t.Fatal("unavailable runtime probe changed activity or launched resources")
	}
}

func TestTrackerIntakeClaimReconciliationStopsPossibleChatControllerBeforeRetry(t *testing.T) {
	m, st, _, _ := newManager()
	chat := &recordingLauncher{}
	m.chat = chat
	m.runBackground = func(work func()) { work() }
	rec := domain.SessionRecord{
		ID: "mer-chat-intake", ProjectID: "mer", Kind: domain.KindWorker,
		IssueID: "github:acme/mer#44",
		Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
		Activity: domain.Activity{State: domain.ActivityIdle},
	}
	st.sessions[rec.ID] = rec
	key := "mer\x00github:acme/mer#44"
	st.trackerIntakePending[key] = rec.ID
	st.trackerIntakeRecovery[rec.ID] = domain.TrackerIntakeRecoveryReservation{
		Branch:             "ao/mer-chat-intake/root",
		WorkspacePath:      "/ws/mer-chat-intake",
		WorkspaceRepoPath:  "/ws/mer-chat-intake",
		ControllerPossible: true,
	}

	if err := m.ScheduleTrackerIntakeClaimReconciliation(context.Background()); err != nil {
		t.Fatalf("ScheduleTrackerIntakeClaimReconciliation(): %v", err)
	}
	if len(chat.stopped) != 1 || chat.stopped[0] != rec.ID {
		t.Fatalf("stopped controllers = %v, want %s", chat.stopped, rec.ID)
	}
	if got := st.trackerIntakePending[key]; got != "" {
		t.Fatalf("pending claim after confirmed controller stop = %q, want released", got)
	}
	if got := st.trackerIntakeHandled[key]; got != "" {
		t.Fatalf("controller metadata inferred prompt delivery: handled=%q", got)
	}
}

type failingStopChatLauncher struct {
	*recordingLauncher
	err error
}

func (l *failingStopChatLauncher) StopChat(_ context.Context, id domain.SessionID) error {
	l.stopped = append(l.stopped, id)
	return l.err
}

func TestTrackerIntakeClaimReconciliationPreservesChatClaimWhenControllerStopIsUnconfirmed(t *testing.T) {
	m, st, _, ws := newManager()
	stopErr := errors.New("controller owner unavailable")
	chat := &failingStopChatLauncher{recordingLauncher: &recordingLauncher{}, err: stopErr}
	m.chat = chat
	m.runBackground = func(work func()) { work() }
	rec := domain.SessionRecord{
		ID: "mer-chat-intake", ProjectID: "mer", Kind: domain.KindWorker,
		Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
		Activity: domain.Activity{State: domain.ActivityIdle},
	}
	st.sessions[rec.ID] = rec
	key := "mer\x00github:acme/mer#45"
	st.trackerIntakePending[key] = rec.ID
	st.trackerIntakeRecovery[rec.ID] = domain.TrackerIntakeRecoveryReservation{
		Branch:             "ao/mer-chat-intake/root",
		WorkspacePath:      "/ws/mer-chat-intake",
		WorkspaceRepoPath:  "/ws/mer-chat-intake",
		ControllerPossible: true,
	}

	if err := m.ScheduleTrackerIntakeClaimReconciliation(context.Background()); err != nil {
		t.Fatalf("ScheduleTrackerIntakeClaimReconciliation(): %v", err)
	}
	if got := st.trackerIntakePending[key]; got != rec.ID {
		t.Fatalf("pending claim after unconfirmed controller stop = %q, want %q", got, rec.ID)
	}
	if stored := st.sessions[rec.ID]; stored.IsTerminated {
		t.Fatalf("unconfirmed controller session was terminated: %+v", stored)
	}
	if ws.destroyed != 0 {
		t.Fatalf("workspace cleanup calls = %d, want none while controller may be alive", ws.destroyed)
	}
}

func TestStartupHealthDoesNotWaitForInterruptedTrackerChatCleanup(t *testing.T) {
	m, st, _, ws := newManager()
	chat := &recordingLauncher{}
	m.chat = chat
	rec := startupChatRecord()
	rec.ID = "mer-chat-intake-cleanup"
	rec.IssueID = "github:acme/mer#451"
	rec.Metadata.ProviderConversationID = ""
	rec.Metadata.ControllerGeneration = ""
	st.sessions[rec.ID] = rec
	key := "mer\x00" + string(rec.IssueID)
	st.trackerIntakePending[key] = rec.ID
	st.trackerIntakeRecovery[rec.ID] = domain.TrackerIntakeRecoveryReservation{
		Branch: rec.Metadata.Branch, WorkspacePath: rec.Metadata.WorkspacePath,
		WorkspaceRepoPath: rec.Metadata.WorkspaceRepoPath, ControllerPossible: true,
	}
	cleanupStarted := make(chan struct{})
	releaseCleanup := make(chan struct{})
	ws.destroyInfoHook = func(ports.WorkspaceInfo) {
		close(cleanupStarted)
		<-releaseCleanup
	}

	returned := make(chan error, 1)
	go func() { returned <- m.ReconcileBackground(context.Background()) }()
	select {
	case err := <-returned:
		if err != nil {
			close(releaseCleanup)
			t.Fatalf("ReconcileBackground(): %v", err)
		}
	case <-time.After(time.Second):
		close(releaseCleanup)
		t.Fatal("startup live pass blocked on interrupted tracker Chat cleanup")
	}
	select {
	case <-cleanupStarted:
	case <-time.After(time.Second):
		close(releaseCleanup)
		t.Fatal("per-claim background cleanup did not start")
	}
	close(releaseCleanup)
	waitCtx, cancelWait := context.WithTimeout(context.Background(), time.Second)
	defer cancelWait()
	if err := m.WaitBackgroundWorkers(waitCtx); err != nil {
		t.Fatalf("WaitBackgroundWorkers(): %v", err)
	}
}

func TestStartupHealthPendingDeliveredTrackerChatReattachesWithoutReplay(t *testing.T) {
	m, st, _, _ := newManager()
	launcher := &healthCheckLauncher{}
	m.chat = launcher
	m.runBackground = func(work func()) { work() }
	rec := startupChatRecord()
	rec.ID = "mer-chat-intake-delivered"
	rec.IssueID = "github:acme/mer#46"
	rec.Metadata.ControllerGeneration = "controller-46"
	st.sessions[rec.ID] = rec
	key := "mer\x00" + string(rec.IssueID)
	st.trackerIntakePending[key] = rec.ID
	st.trackerIntakeRecovery[rec.ID] = domain.TrackerIntakeRecoveryReservation{
		Branch: rec.Metadata.Branch, WorkspacePath: rec.Metadata.WorkspacePath,
		WorkspaceRepoPath: rec.Metadata.WorkspaceRepoPath, ControllerPossible: true, DeliveryPossible: true,
	}

	if err := m.ReconcileBackground(context.Background()); err != nil {
		t.Fatalf("ReconcileBackground(): %v", err)
	}
	if len(launcher.checks) != 1 || !launcher.checks[0].ReconnectOnly {
		t.Fatalf("pending delivered chat reconnects = %+v, want one reconnect-only start", launcher.checks)
	}
	if st.trackerIntakePending[key] != "" || st.trackerIntakeHandled[key] != rec.ID {
		t.Fatalf("reattached chat claim pending=%q handled=%q", st.trackerIntakePending[key], st.trackerIntakeHandled[key])
	}
}

func TestStartupHealthPendingDeliveredTrackerChatRunsPastAsyncClaimInspection(t *testing.T) {
	m, st, _, _ := newManager()
	launcher := &healthCheckLauncher{}
	m.chat = launcher
	rec := startupChatRecord()
	rec.ID = "mer-chat-intake-async-claim"
	rec.IssueID = "github:acme/mer#461"
	rec.Metadata.ControllerGeneration = "controller-461"
	st.sessions[rec.ID] = rec
	key := "mer\x00" + string(rec.IssueID)
	st.trackerIntakePending[key] = rec.ID
	st.trackerIntakeRecovery[rec.ID] = domain.TrackerIntakeRecoveryReservation{
		Branch: rec.Metadata.Branch, WorkspacePath: rec.Metadata.WorkspacePath,
		WorkspaceRepoPath: rec.Metadata.WorkspaceRepoPath, ControllerPossible: true, DeliveryPossible: true,
	}
	claimStarted := make(chan struct{})
	releaseClaim := make(chan struct{})
	var hookMu sync.Mutex
	firstLookup := true
	st.trackerIntakeRecoveryHook = func(domain.SessionID) {
		hookMu.Lock()
		block := firstLookup
		firstLookup = false
		hookMu.Unlock()
		if block {
			close(claimStarted)
			<-releaseClaim
		}
	}
	m.runBackground = func(work func()) {
		go work()
		select {
		case <-claimStarted:
		case <-time.After(time.Second):
			t.Fatal("claim reconciliation did not begin")
		}
	}

	if err := m.ReconcileBackground(context.Background()); err != nil {
		close(releaseClaim)
		t.Fatalf("ReconcileBackground(): %v", err)
	}
	close(releaseClaim)
	waitCtx, cancelWait := context.WithTimeout(context.Background(), time.Second)
	defer cancelWait()
	if err := m.WaitBackgroundWorkers(waitCtx); err != nil {
		t.Fatalf("WaitBackgroundWorkers(): %v", err)
	}
	if len(launcher.checks) != 1 || !launcher.checks[0].ReconnectOnly {
		t.Fatalf("pending delivered chat reconnects = %+v, want health check while claim lookup is blocked", launcher.checks)
	}
	if st.trackerIntakePending[key] != "" || st.trackerIntakeHandled[key] != rec.ID {
		t.Fatalf("async claim chat pending=%q handled=%q", st.trackerIntakePending[key], st.trackerIntakeHandled[key])
	}
}

func TestStartupReaperDoesNotDestroyPendingTrackerIntakeAdoption(t *testing.T) {
	m, st, rt, _ := newManager()
	id := domain.SessionID("mer-intake-adoption")
	issueID := domain.IssueID("github:acme/mer#4611")
	key := "mer\x00" + string(issueID)
	st.sessions[id] = domain.SessionRecord{
		ID: id, ProjectID: "mer", IssueID: issueID, Kind: domain.KindWorker, Harness: domain.HarnessCodex,
		IsTerminated: true, Activity: domain.Activity{State: domain.ActivityExited},
		Metadata: domain.SessionMetadata{
			WorkspacePath: "/ws/intake-adoption", Branch: "b",
			RuntimeHandleID: "replacement-runtime", RuntimeLaunchID: "replacement-launch",
		},
	}
	st.trackerIntakePending[key] = id
	st.trackerIntakeRecovery[id] = domain.TrackerIntakeRecoveryReservation{
		WorkspacePath: "/ws/intake-adoption", RuntimeLaunchID: "replacement-launch",
		RuntimeHandleIDs: []string{"replacement-runtime"}, DeliveryPossible: true,
	}
	rt.aliveByHandle = map[string]bool{"replacement-runtime": true}

	claimStarted := make(chan struct{})
	releaseClaim := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseClaim) }) }
	defer release()
	var hookMu sync.Mutex
	firstLookup := true
	st.trackerIntakeRecoveryHook = func(domain.SessionID) {
		hookMu.Lock()
		block := firstLookup
		firstLookup = false
		hookMu.Unlock()
		if block {
			close(claimStarted)
			<-releaseClaim
		}
	}
	m.runBackground = func(work func()) {
		go work()
		select {
		case <-claimStarted:
		case <-time.After(time.Second):
			t.Fatal("claim reconciliation did not begin")
		}
	}

	if err := m.ReconcileBackground(context.Background()); err != nil {
		t.Fatalf("ReconcileBackground(): %v", err)
	}
	if rt.destroyed != 0 {
		t.Fatalf("startup reaper destroyed pending replacement %d time(s)", rt.destroyed)
	}
	release()
	waitCtx, cancelWait := context.WithTimeout(context.Background(), time.Second)
	defer cancelWait()
	if err := m.WaitBackgroundWorkers(waitCtx); err != nil {
		t.Fatalf("WaitBackgroundWorkers(): %v", err)
	}
	got := st.sessions[id]
	if got.IsTerminated || got.Activity.State != domain.ActivityIdle ||
		got.Metadata.RuntimeHandleID != "replacement-runtime" || got.Metadata.RuntimeLaunchID != "replacement-launch" {
		t.Fatalf("adopted startup owner = %+v, want live replacement", got)
	}
	if rt.destroyed != 0 || st.trackerIntakePending[key] != id {
		t.Fatalf("startup adoption destroyed runtime=%d or settled pending=%q", rt.destroyed, st.trackerIntakePending[key])
	}
}

func TestStartupHealthPendingDeliveredTrackerChatMissingHostSettlesClaim(t *testing.T) {
	m, st, _, _ := newManager()
	launcher := &healthCheckLauncher{err: ports.ErrChatHostNotRunning}
	m.chat = launcher
	m.runBackground = func(work func()) { work() }
	rec := startupChatRecord()
	rec.ID = "mer-chat-intake-missing-host"
	rec.IssueID = "github:acme/mer#460"
	rec.Metadata.ControllerGeneration = "controller-460"
	st.sessions[rec.ID] = rec
	key := "mer\x00" + string(rec.IssueID)
	st.trackerIntakePending[key] = rec.ID
	st.trackerIntakeRecovery[rec.ID] = domain.TrackerIntakeRecoveryReservation{
		Branch: rec.Metadata.Branch, WorkspacePath: rec.Metadata.WorkspacePath,
		WorkspaceRepoPath: rec.Metadata.WorkspaceRepoPath, ControllerPossible: true, DeliveryPossible: true,
	}

	if err := m.ReconcileBackground(context.Background()); err != nil {
		t.Fatalf("ReconcileBackground(): %v", err)
	}
	if got := st.sessions[rec.ID].Activity.State; got != domain.ActivityExited {
		t.Fatalf("missing-host chat activity = %q, want exited", got)
	}
	if st.trackerIntakePending[key] != "" || st.trackerIntakeHandled[key] != rec.ID {
		t.Fatalf("missing-host claim pending=%q handled=%q", st.trackerIntakePending[key], st.trackerIntakeHandled[key])
	}
}

func TestStartupHealthMissingTrackerChatSettlementFailureRemainsResumable(t *testing.T) {
	m, st, _, ws := newManager()
	commitErr := errors.New("commit stopped claim")
	launcher := &healthCheckLauncher{err: ports.ErrChatHostNotRunning}
	m.chat = launcher
	m.runBackground = func(work func()) { work() }
	rec := startupChatRecord()
	rec.ID = "mer-chat-intake-missing-host-retry"
	rec.IssueID = "github:acme/mer#462"
	rec.Metadata.ControllerGeneration = "controller-462"
	st.sessions[rec.ID] = rec
	key := "mer\x00" + string(rec.IssueID)
	st.trackerIntakePending[key] = rec.ID
	st.trackerIntakeRecovery[rec.ID] = domain.TrackerIntakeRecoveryReservation{
		Branch: rec.Metadata.Branch, WorkspacePath: rec.Metadata.WorkspacePath,
		WorkspaceRepoPath: rec.Metadata.WorkspaceRepoPath, ControllerPossible: true, DeliveryPossible: true,
	}
	st.trackerIntakeCommitStoppedErr = commitErr

	if err := m.checkSessionHealth(context.Background(), rec); !errors.Is(err, commitErr) {
		t.Fatalf("checkSessionHealth() error = %v, want atomic settlement failure", err)
	}
	if got := st.sessions[rec.ID]; got.IsTerminated || got.Activity.State != domain.ActivityExited {
		t.Fatalf("failed settlement changed stopped resumable session: %+v", got)
	}
	if got := st.trackerIntakeRecovery[rec.ID]; got.CapacityReleased {
		t.Fatalf("failed atomic settlement partially released capacity: %+v", got)
	}
	if st.trackerIntakePending[key] != rec.ID || ws.destroyed != 0 {
		t.Fatalf("failed settlement pending=%q workspace destroys=%d", st.trackerIntakePending[key], ws.destroyed)
	}

	st.trackerIntakeCommitStoppedErr = nil
	if err := m.ReconcileBackground(context.Background()); err != nil {
		t.Fatalf("ReconcileBackground() retry: %v", err)
	}
	if st.trackerIntakePending[key] != "" || st.trackerIntakeHandled[key] != rec.ID || ws.destroyed != 0 {
		t.Fatalf("retried settlement pending=%q handled=%q workspace destroys=%d", st.trackerIntakePending[key], st.trackerIntakeHandled[key], ws.destroyed)
	}
}

func TestScheduledClaimReconciliationSettlesDeliveredChatThatExitedAfterStartup(t *testing.T) {
	m, st, _, _ := newManager()
	launcher := &healthCheckLauncher{err: ports.ErrChatHostNotRunning}
	m.chat = launcher
	m.runBackground = func(work func()) { work() }
	rec := startupChatRecord()
	rec.ID = "mer-chat-intake-exited-after-startup"
	rec.IssueID = "github:acme/mer#463"
	rec.Activity.State = domain.ActivityExited
	rec.Metadata.ControllerGeneration = "controller-463"
	st.sessions[rec.ID] = rec
	key := "mer\x00" + string(rec.IssueID)
	st.trackerIntakePending[key] = rec.ID
	st.trackerIntakeRecovery[rec.ID] = domain.TrackerIntakeRecoveryReservation{
		Branch: rec.Metadata.Branch, WorkspacePath: rec.Metadata.WorkspacePath,
		WorkspaceRepoPath: rec.Metadata.WorkspaceRepoPath, ControllerPossible: true, DeliveryPossible: true,
	}
	fenced := false
	launcher.onStart = func(ChatStart) {
		fenced = m.agentOperationIs(rec.ID, agentOperationReconcile)
	}

	if err := m.ScheduleTrackerIntakeClaimReconciliation(context.Background()); err != nil {
		t.Fatalf("ScheduleTrackerIntakeClaimReconciliation(): %v", err)
	}
	if !fenced || len(launcher.checks) != 1 || !launcher.checks[0].ReconnectOnly {
		t.Fatalf("exited Chat health check fenced=%t checks=%+v", fenced, launcher.checks)
	}
	if st.trackerIntakePending[key] != "" || st.trackerIntakeHandled[key] != rec.ID {
		t.Fatalf("exited Chat claim pending=%q handled=%q", st.trackerIntakePending[key], st.trackerIntakeHandled[key])
	}
}

// flakyStartupLauncher fails reattach attempts until failures runs out, then
// reports a live controller the way a successful reconnect does.
type flakyStartupLauncher struct {
	recordingLauncher
	mu       sync.Mutex
	failures int
	err      error
	attempts []ChatStart
	attached bool
}

func (l *flakyStartupLauncher) StartChat(_ context.Context, cfg ChatStart) (ChatStarted, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.attempts = append(l.attempts, cfg)
	if l.failures != 0 {
		l.failures--
		return ChatStarted{}, l.err
	}
	l.attached = true
	return ChatStarted{}, nil
}

func (l *flakyStartupLauncher) HasLiveChatController(domain.SessionID) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.attached
}

func (l *flakyStartupLauncher) attemptCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.attempts)
}

func (l *flakyStartupLauncher) setAttached() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.attached = true
}

func startupChatRecord() domain.SessionRecord {
	return domain.SessionRecord{
		ID: "mer-chat", ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
		Metadata: domain.SessionMetadata{WorkspacePath: "/ws/chat", Branch: "ao/chat/root", ProviderConversationID: "thread-1"},
		Activity: domain.Activity{State: domain.ActivityIdle},
	}
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestStartupChatCheckRetriesTransientFailure(t *testing.T) {
	for name, cause := range map[string]error{
		// The production failure: the check spent its deadline waiting for the writer.
		"deadline":     fmt.Errorf("reconcile conversation authentication: %w", context.DeadlineExceeded),
		"inconclusive": fmt.Errorf("persistent host: %w", ports.ErrChatRecoveryInconclusive),
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			m, st, rt, ws := newLifecycleManager()
			launcher := &flakyStartupLauncher{failures: 2, err: cause}
			m.chat = launcher
			m.startupHealthRetryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
			rec := startupChatRecord()
			st.sessions[rec.ID] = rec
			if err := m.ReconcileBackground(ctx); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the retry to reattach", func() bool { return launcher.HasLiveChatController(rec.ID) })
			waitFor(t, "ready readiness", func() bool { return m.SessionStatusReadiness(st.sessions[rec.ID]) == "ready" })
			if got := launcher.attemptCount(); got != 3 {
				t.Fatalf("attempts = %d, want the startup check plus two retries", got)
			}
			for i, attempt := range launcher.attempts {
				if !attempt.ReconnectOnly {
					t.Fatalf("attempt %d may launch a provider: %+v", i, attempt)
				}
			}
			if rt.created != 0 || len(ws.restoreConfigs) != 0 || st.sessions[rec.ID].Activity != rec.Activity {
				t.Fatal("retry launched resources or changed activity")
			}
		})
	}
}

func TestStartupChatCheckDoesNotRetryPermanentFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m, st, _, _ := newLifecycleManager()
	launcher := &flakyStartupLauncher{failures: -1, err: errors.New("provider rejected the permission mode")}
	m.chat = launcher
	m.startupHealthRetryDelays = []time.Duration{time.Millisecond}
	rec := startupChatRecord()
	st.sessions[rec.ID] = rec
	if err := m.ReconcileBackground(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	if got := launcher.attemptCount(); got != 1 {
		t.Fatalf("attempts = %d, want no retry", got)
	}
	if got := m.SessionStatusReadiness(st.sessions[rec.ID]); got != "unavailable" {
		t.Fatalf("readiness = %s, want unavailable so Resume is offered", got)
	}
}

func TestStartupChatCheckRetryStopsOnceReattached(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m, st, _, _ := newLifecycleManager()
	launcher := &flakyStartupLauncher{failures: -1, err: ports.ErrChatRecoveryInconclusive}
	m.chat = launcher
	m.startupHealthRetryDelays = []time.Duration{20 * time.Millisecond, time.Millisecond}
	rec := startupChatRecord()
	st.sessions[rec.ID] = rec
	if err := m.ReconcileBackground(ctx); err != nil {
		t.Fatal(err)
	}
	launcher.setAttached() // Resume reconnected before the first retry.
	time.Sleep(80 * time.Millisecond)
	if got := launcher.attemptCount(); got != 1 {
		t.Fatalf("attempts = %d, want the retry to leave a reattached chat alone", got)
	}
	if got := m.SessionStatusReadiness(st.sessions[rec.ID]); got != "ready" {
		t.Fatalf("readiness = %s, want the reattached chat settled as ready", got)
	}
}

func TestStartupChatCheckStaysCheckingWhileRetryPending(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m, st, _, _ := newLifecycleManager()
	launcher := &flakyStartupLauncher{failures: 1, err: ports.ErrChatRecoveryInconclusive}
	m.chat = launcher
	m.startupHealthRetryDelays = []time.Duration{100 * time.Millisecond}
	rec := startupChatRecord()
	st.sessions[rec.ID] = rec
	if err := m.ReconcileBackground(ctx); err != nil {
		t.Fatal(err)
	}
	// The startup attempt failed, but a reattach is scheduled: clients must show
	// a reconnect in progress, not offer Resume.
	if got := m.SessionStatusReadiness(st.sessions[rec.ID]); got != "checking" {
		t.Fatalf("readiness while a retry is pending = %s, want checking", got)
	}
	waitFor(t, "the retry to reattach", func() bool { return launcher.HasLiveChatController(rec.ID) })
	waitFor(t, "ready readiness", func() bool { return m.SessionStatusReadiness(st.sessions[rec.ID]) == "ready" })
}

func TestStartupChatCheckRetryGivesUpAfterSchedule(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m, st, _, _ := newLifecycleManager()
	launcher := &flakyStartupLauncher{failures: -1, err: ports.ErrChatRecoveryInconclusive}
	m.chat = launcher
	m.startupHealthRetryDelays = []time.Duration{time.Millisecond, time.Millisecond}
	rec := startupChatRecord()
	st.sessions[rec.ID] = rec
	if err := m.ReconcileBackground(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "every scheduled retry", func() bool { return launcher.attemptCount() == 3 })
	time.Sleep(20 * time.Millisecond)
	if got := launcher.attemptCount(); got != 3 {
		t.Fatalf("attempts = %d, want one per scheduled delay", got)
	}
	if got := m.SessionStatusReadiness(st.sessions[rec.ID]); got != "unavailable" {
		t.Fatalf("readiness = %s, want unavailable so Resume is offered", got)
	}
}

// Builds before background branch naming left this state; it is still rolled back.
func TestStartupHealthCleansOnlyUncommittedSetup(t *testing.T) {
	for _, scenario := range []string{"clean", "dirty", "committed", "runtime", "provider", "setup-done"} {
		t.Run(scenario, func(t *testing.T) {
			m, st, ws, _ := newGitTaskPreparationManager(t)
			rec, err := st.CreateSession(t.Context(), domain.SessionRecord{ProjectID: "mer", Kind: domain.KindWorker, Mode: domain.SessionModeTUI, Harness: domain.HarnessClaudeCode, ClientRequestID: "create-worker", ProvisionSteps: []domain.SessionProvisionStep{{ID: domain.SessionProvisionStepSetup, Status: domain.SessionProvisionStepRunning}}})
			if err != nil {
				t.Fatal(err)
			}
			root, err := ws.Create(t.Context(), ports.WorkspaceConfig{ProjectID: "mer", SessionID: rec.ID, Branch: "ao/login/root", BaseBranch: "main"})
			if err != nil {
				t.Fatal(err)
			}
			rec.Metadata.WorkspacePath, rec.Metadata.Branch, rec.Metadata.WorkspaceRepoPath = root.Path, root.Branch, root.RepoPath
			switch scenario {
			case "dirty":
				if err := os.WriteFile(filepath.Join(root.Path, "keep"), []byte("keep"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "committed":
				rec.ClientRequestCommitted = true
			case "runtime":
				rec.Metadata.RuntimeHandleID = "live-runtime"
			case "provider":
				rec.Metadata.ProviderConversationID = "live-provider"
			case "setup-done":
				rec.ProvisionSteps[0].Status = domain.SessionProvisionStepDone
			}
			st.sessions[rec.ID] = rec
			_ = m.checkSessionHealth(t.Context(), rec)
			_, found := st.sessions[rec.ID]
			_, pathErr := os.Stat(root.Path)
			if scenario == "clean" {
				if found || !errors.Is(pathErr, os.ErrNotExist) {
					t.Fatalf("unfinished clean request remains: found=%v path=%v", found, pathErr)
				}
			} else if !found || pathErr != nil {
				t.Fatalf("protected request or workspace lost: found=%v path=%v", found, pathErr)
			}
		})
	}
}
