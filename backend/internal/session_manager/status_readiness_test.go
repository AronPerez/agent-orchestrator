package sessionmanager

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func TestStatusReadinessWaitsForRecoveryAndAllowsRetry(t *testing.T) {
	m, st, rt, _ := newManager()
	rec := domain.SessionRecord{ID: "s1", ProjectID: "mer", Harness: domain.HarnessClaudeCode,
		Activity: domain.Activity{State: domain.ActivityActive, LastActivityAt: time.Unix(100, 0)},
		Metadata: domain.SessionMetadata{Branch: "ao/s1", WorkspacePath: "/wt/s1", RuntimeHandleID: "s1"}}
	st.sessions[rec.ID] = rec
	if got := m.SessionStatusReadiness(rec); got != "checking" {
		t.Fatalf("before recovery = %s", got)
	}
	rt.aliveErr = errors.New("runtime probe unavailable")
	if err := m.ReconcileBackground(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := m.SessionStatusReadiness(rec); got != "unavailable" {
		t.Fatalf("failed probe = %s", got)
	}
	if st.sessions[rec.ID].Activity != rec.Activity {
		t.Fatal("failed probe changed activity")
	}
	rt.aliveErr = nil
	rt.aliveByHandle = map[string]bool{"s1": true}
	if _, err := m.ResumeAgentWithMode(context.Background(), rec.ID); err != nil {
		t.Fatal(err)
	}
	if got := m.SessionStatusReadiness(st.sessions[rec.ID]); got != "ready" {
		t.Fatalf("retry = %s", got)
	}
	if rt.created != 0 {
		t.Fatal("retry spawned a duplicate of a surviving runtime")
	}
}

type stubbornAliveRuntime struct {
	*fakeRuntime
	entered chan domain.SessionID
	release chan struct{}
}

func (r *stubbornAliveRuntime) IsAlive(_ context.Context, handle ports.RuntimeHandle) (bool, error) {
	r.entered <- domain.SessionID(handle.ID)
	<-r.release
	return true, nil
}

func TestStatusReadinessDoesNotOfferRetryWhileRecoveryOwnsSession(t *testing.T) {
	m, st, rt, _ := newManager()
	rec := domain.SessionRecord{ID: "s1", ProjectID: "mer", Harness: domain.HarnessClaudeCode,
		Activity: domain.Activity{State: domain.ActivityActive},
		Metadata: domain.SessionMetadata{Branch: "ao/s1", WorkspacePath: "/wt/s1", RuntimeHandleID: "s1"}}
	st.sessions[rec.ID] = rec
	blocked := &stubbornAliveRuntime{fakeRuntime: rt, entered: make(chan domain.SessionID, 1), release: make(chan struct{})}
	m.runtime = blocked
	m.statusVerificationLimit = time.Nanosecond
	finished := make(chan error, 1)
	go func() { finished <- m.ReconcileBackground(context.Background()) }()
	<-blocked.entered
	time.Sleep(time.Millisecond)
	if got := m.SessionStatusReadiness(rec); got != "checking" {
		t.Fatalf("owned recovery = %s, want checking until retry can acquire the session", got)
	}
	close(blocked.release)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if got := m.SessionStatusReadiness(rec); got != "ready" {
		t.Fatalf("late recovery = %s", got)
	}
	if st.sessions[rec.ID].Activity != rec.Activity {
		t.Fatal("recovery invented activity")
	}
}

type deadlineAwareRuntime struct {
	*fakeRuntime
	entered chan struct{}
}

func (r *deadlineAwareRuntime) IsAlive(ctx context.Context, _ ports.RuntimeHandle) (bool, error) {
	close(r.entered)
	<-ctx.Done()
	return false, ctx.Err()
}

func TestStatusReadinessDeadlineReleasesSessionForRetry(t *testing.T) {
	m, st, rt, _ := newManager()
	rec := domain.SessionRecord{ID: "s1", ProjectID: "mer", Harness: domain.HarnessClaudeCode,
		Activity: domain.Activity{State: domain.ActivityActive},
		Metadata: domain.SessionMetadata{Branch: "ao/s1", WorkspacePath: "/wt/s1", RuntimeHandleID: "s1"}}
	st.sessions[rec.ID] = rec
	deadlineRuntime := &deadlineAwareRuntime{fakeRuntime: rt, entered: make(chan struct{})}
	m.runtime = deadlineRuntime
	m.statusVerificationLimit = 10 * time.Millisecond
	finished := make(chan error, 1)
	go func() { finished <- m.ReconcileBackground(context.Background()) }()
	<-deadlineRuntime.entered
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if got := m.SessionStatusReadiness(rec); got != "unavailable" {
		t.Fatalf("deadline = %s, want unavailable", got)
	}
	rt.aliveByHandle = map[string]bool{"s1": true}
	m.runtime = rt
	if _, err := m.ResumeAgentWithMode(context.Background(), rec.ID); err != nil {
		t.Fatalf("retry after deadline: %v", err)
	}
	if got := m.SessionStatusReadiness(st.sessions[rec.ID]); got != "ready" {
		t.Fatalf("retry = %s, want ready", got)
	}
}

func TestStatusReadinessDiscoveryFailureIsUnavailable(t *testing.T) {
	m, st, _, _ := newManager()
	m.chat = &recordingLauncher{}
	st.listAllErr = errors.New("storage unavailable")
	if err := m.ReconcileBackground(context.Background()); err == nil {
		t.Fatal("expected discovery failure")
	}
	if got := m.SessionStatusReadiness(domain.SessionRecord{ID: "s1"}); got != "unavailable" {
		t.Fatalf("readiness = %s", got)
	}
	if !m.ChatControllerStopped("s1") {
		t.Fatal("missed a stopped controller after failed discovery")
	}
}

func TestChatControllerStoppedOnceNoCheckRuns(t *testing.T) {
	m, _, _, _ := newManager()
	rec := domain.SessionRecord{ID: "chat", Mode: domain.SessionModeChat, Activity: domain.Activity{State: domain.ActivityWaitingInput}}
	launcher := &recordingLauncher{}
	m.chat = launcher
	if m.ChatControllerStopped(rec.ID) {
		t.Fatal("treated as stopped before discovery")
	}
	m.beginStatusRecovery(rec.ID)
	m.finishStatusRecovery(t.Context(), rec, errors.New("no observation"))
	if !m.ChatControllerStopped(rec.ID) {
		t.Fatal("missed a stopped controller after failed recovery")
	}
	m.beginStatusRecovery(rec.ID)
	if m.ChatControllerStopped(rec.ID) {
		t.Fatal("treated as stopped during retry")
	}
	m.finishStatusRecovery(t.Context(), rec, nil)
	if !m.ChatControllerStopped(rec.ID) {
		t.Fatal("missed stopped controller after successful retry")
	}
	launcher.live = true
	if m.ChatControllerStopped(rec.ID) {
		t.Fatal("treated live controller as stopped")
	}
	m.chat = nil
	if m.ChatControllerStopped(rec.ID) {
		t.Fatal("treated absent launcher as stopped")
	}
}

func TestStatusReadinessClaimLookupFailureRetriesThenIsUnavailable(t *testing.T) {
	m, st, _, _ := newManager()
	m.startupHealthRetryDelays = []time.Duration{time.Millisecond}
	rec := domain.SessionRecord{
		ID: "chat-claim-lookup", ProjectID: "mer", Harness: domain.HarnessClaudeCode,
		Mode: domain.SessionModeChat, Activity: domain.Activity{State: domain.ActivityActive},
		Metadata: domain.SessionMetadata{
			Branch: "ao/chat-claim-lookup", WorkspacePath: "/wt/chat-claim-lookup",
			ProviderConversationID: "conversation-1", ControllerGeneration: "controller-1",
		},
	}
	st.sessions[rec.ID] = rec
	st.trackerIntakeRecoveryErr = errors.New("tracker intake ledger unavailable")

	if err := m.ReconcileBackground(context.Background()); err != nil {
		t.Fatalf("reconcile background: %v", err)
	}
	if got := m.SessionStatusReadiness(rec); got != "checking" {
		t.Fatalf("claim lookup failure readiness during retry = %s, want checking", got)
	}
	waitFor(t, "claim lookup retries to finish", func() bool {
		return m.SessionStatusReadiness(rec) == "unavailable"
	})
}

func TestStatusReadinessFreshSpawnAfterDiscoveryFailureIsReady(t *testing.T) {
	m, st, _, _ := newManager()
	st.listAllErr = errors.New("storage unavailable")
	if err := m.ReconcileBackground(context.Background()); err == nil {
		t.Fatal("expected discovery failure")
	}
	st.listAllErr = nil
	rec, _, _, err := m.Spawn(context.Background(), ports.SpawnConfig{
		ProjectID: "mer",
		Kind:      domain.KindWorker,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.SessionStatusReadiness(rec); got != "ready" {
		t.Fatalf("fresh spawn readiness = %s, want ready", got)
	}
}

func TestStatusReadinessFreshSpawnAfterSuccessfulRecoveryDoesNotChangeRevision(t *testing.T) {
	m, _, _, _ := newManager()
	if err := m.ReconcileBackground(context.Background()); err != nil {
		t.Fatal(err)
	}
	revision := m.StatusRecoveryRevision()
	rec, _, _, err := m.Spawn(context.Background(), ports.SpawnConfig{
		ProjectID: "mer",
		Kind:      domain.KindWorker,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := m.StatusRecoveryRevision(); got != revision {
		t.Fatalf("fresh spawn recovery revision = %d, want %d", got, revision)
	}
	if got := m.SessionStatusReadiness(rec); got != "ready" {
		t.Fatalf("fresh spawn readiness = %s, want ready", got)
	}
}
