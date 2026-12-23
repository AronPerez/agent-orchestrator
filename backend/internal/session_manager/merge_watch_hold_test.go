package sessionmanager

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	prwatchsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/prwatch"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

const watchedPR = "https://github.com/acme/widgets/pull/7"

var watchedAt = time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

type watchNudge struct {
	to      domain.SessionID
	message string
}

type watchNudges struct{ sent []watchNudge }

func (n *watchNudges) NudgeSession(_ context.Context, id domain.SessionID, _, message string) (bool, error) {
	n.sent = append(n.sent, watchNudge{id, message})
	return true, nil
}

type mergeAlert struct {
	store   *sqlite.Store
	lcm     *lifecycle.Manager
	runtime *fakeRuntime
	manager *Manager
	nudges  *watchNudges
	watches *prwatchsvc.Service
}

func newMergeAlert(t *testing.T) *mergeAlert {
	t.Helper()
	store := sqlitetest.MustOpen(t)
	if err := store.UpsertProject(context.Background(), domain.ProjectRecord{ID: "mer", Path: t.TempDir(), RegisteredAt: watchedAt, Config: testRoleAgents()}); err != nil {
		t.Fatal(err)
	}
	a := &mergeAlert{store: store, lcm: lifecycle.New(store, nil), runtime: &fakeRuntime{}, nudges: &watchNudges{}}
	a.manager = New(Deps{Runtime: a.runtime, Agents: singleAgent{agent: &recordingAgent{}}, Workspace: &fakeWorkspace{}, Store: store,
		Messenger: &fakeMessenger{}, Lifecycle: a.lcm, LookPath: func(string) (string, error) { return "/bin/true", nil }})
	a.watches = prwatchsvc.New(prwatchsvc.Deps{Store: store, Nudger: a.nudges, Held: a.manager.DecisionAnswerHeld, HeldLimit: BackgroundStartLimit})
	return a
}

func (a *mergeAlert) session(t *testing.T, kind domain.SessionKind) domain.SessionID {
	t.Helper()
	rec, err := a.store.CreateSession(context.Background(), domain.SessionRecord{ProjectID: "mer", Kind: kind, Harness: domain.HarnessClaudeCode,
		Mode: domain.SessionModeTUI, CreatedAt: watchedAt, UpdatedAt: watchedAt, Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: watchedAt},
		Metadata: domain.SessionMetadata{WorkspacePath: t.TempDir(), Branch: "branch", RuntimeHandleID: "source-runtime",
			RuntimeLaunchID: "source-launch", AgentSessionID: "source-native", Prompt: "task"}})
	if err != nil {
		t.Fatal(err)
	}
	return rec.ID
}

func (a *mergeAlert) watchAndExit(t *testing.T, watcher domain.SessionID) {
	t.Helper()
	ctx := context.Background()
	if err := a.store.WritePR(ctx, domain.PullRequest{URL: watchedPR, SessionID: watcher, Number: 7, UpdatedAt: time.Now()}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := a.watches.Watch(ctx, watcher, watchedPR, "note"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.manager.ExitAgent(ctx, watcher); err != nil {
		t.Fatal(err)
	}
}

func (a *mergeAlert) merge(t *testing.T) {
	t.Helper()
	a.watches.PRSettled(context.Background(), watchedPR, true)
}

func (a *mergeAlert) sweep(t *testing.T) {
	t.Helper()
	if _, err := a.watches.RunDue(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func (a *mergeAlert) state(t *testing.T, id domain.SessionID) domain.ActivityState {
	t.Helper()
	rec, _, err := a.store.GetSession(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return rec.Activity.State
}

func (a *mergeAlert) wantOneNudge(t *testing.T, to domain.SessionID, contains string) {
	t.Helper()
	a.sweep(t)
	a.sweep(t)
	if len(a.nudges.sent) != 1 || a.nudges.sent[0].to != to || !strings.Contains(a.nudges.sent[0].message, contains) {
		t.Fatalf("nudges = %+v, want one to %s holding %q", a.nudges.sent, to, contains)
	}
}

func TestAMergeAlertWaitsForAWatcherThatIsResuming(t *testing.T) {
	a := newMergeAlert(t)
	watcher := a.session(t, domain.KindWorker)
	a.session(t, domain.KindOrchestrator)
	a.watchAndExit(t, watcher)
	a.runtime.onCreate = func() {
		if got := a.state(t, watcher); got != domain.ActivityExited {
			t.Fatalf("watcher mid-resume reads %q, want exited", got)
		}
		a.merge(t)
		a.sweep(t)
	}
	if _, err := a.manager.ResumeAgentWithMode(context.Background(), watcher); err != nil {
		t.Fatal(err)
	}
	a.wantOneNudge(t, watcher, "Merge watch: PR #7 has merged.")
}

func TestAMergeAlertWaitsForAWatcherThatIsSwitchingAgents(t *testing.T) {
	a := newMergeAlert(t)
	watcher := a.session(t, domain.KindWorker)
	a.session(t, domain.KindOrchestrator)
	a.watchAndExit(t, watcher)
	a.runtime.onDestroy = func(int, ports.RuntimeHandle) {
		a.runtime.onDestroy = nil
		if got := a.state(t, watcher); got != domain.ActivityExited {
			t.Fatalf("watcher mid-switch reads %q, want exited", got)
		}
		a.merge(t)
		a.sweep(t)
	}
	if err := a.manager.SwitchTUIProvider(context.Background(), watcher, domain.ProviderSwitchRequest{TargetHarness: domain.HarnessCodex, HandoffNote: "note"}); err != nil {
		t.Fatal(err)
	}
	a.wantOneNudge(t, watcher, "Merge watch: PR #7 has merged.")
}

func TestAMergeAlertIsKeptWhileNothingCanTakeItYet(t *testing.T) {
	t.Run("the watcher is resuming and there is no orchestrator", func(t *testing.T) {
		a := newMergeAlert(t)
		watcher := a.session(t, domain.KindWorker)
		a.watchAndExit(t, watcher)
		a.runtime.onCreate = func() { a.merge(t); a.sweep(t) }
		if _, err := a.manager.ResumeAgentWithMode(context.Background(), watcher); err != nil {
			t.Fatal(err)
		}
		a.wantOneNudge(t, watcher, "Merge watch: PR #7 has merged.")
	})
	t.Run("the watching orchestrator is resuming", func(t *testing.T) {
		a := newMergeAlert(t)
		watcher := a.session(t, domain.KindOrchestrator)
		a.watchAndExit(t, watcher)
		a.runtime.onCreate = func() { a.merge(t); a.sweep(t) }
		if _, err := a.manager.ResumeAgentWithMode(context.Background(), watcher); err != nil {
			t.Fatal(err)
		}
		a.wantOneNudge(t, watcher, "Merge watch: PR #7 has merged.")
	})
	t.Run("the watcher ended and the orchestrator is resuming", func(t *testing.T) {
		a := newMergeAlert(t)
		watcher := a.session(t, domain.KindWorker)
		orchestrator := a.session(t, domain.KindOrchestrator)
		a.watchAndExit(t, watcher)
		if err := a.lcm.MarkTerminated(context.Background(), watcher); err != nil {
			t.Fatal(err)
		}
		if _, err := a.manager.ExitAgent(context.Background(), orchestrator); err != nil {
			t.Fatal(err)
		}
		a.runtime.onCreate = func() { a.merge(t); a.sweep(t) }
		if _, err := a.manager.ResumeAgentWithMode(context.Background(), orchestrator); err != nil {
			t.Fatal(err)
		}
		a.wantOneNudge(t, orchestrator, "which has ended")
	})
}
