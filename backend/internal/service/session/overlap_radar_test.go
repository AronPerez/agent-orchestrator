package session

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/sessionguard"
	"github.com/aoagents/agent-orchestrator/backend/internal/workspacewatch"
)

// startOverlapRadar runs the daemon-owned radar until the returned stop runs.
func startOverlapRadar(t *testing.T, svc *Service) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		svc.RunProjectOverlapNoticeRadar(ctx)
		close(done)
	}()
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
	t.Cleanup(stop)
	return stop
}

func waitForOverlapNudges(t *testing.T, nudger *recordingOverlapNudger, count int, why string) {
	t.Helper()
	for range count {
		select {
		case <-nudger.callCh:
		case <-time.After(5 * time.Second):
			t.Fatal(why)
		}
	}
}

func waitForOverlapScan(t *testing.T, store *memoryOverlapNoticeStore) {
	t.Helper()
	select {
	case <-store.listNoticeCh:
	case <-time.After(5 * time.Second):
		t.Fatal("radar did not finish its initial scan")
	}
}

func TestRunProjectOverlapNoticeRadarCoalescesMetadataBursts(t *testing.T) {
	store := newMemoryOverlapNoticeStore()
	store.listNoticeCh = make(chan struct{}, 128)
	store.projects["demo"] = domain.ProjectRecord{ID: "demo"}
	store.sessions["demo-a"] = overlapSession("demo-a", newWorkspaceRepo(t))
	store.sessions["demo-b"] = overlapSession("demo-b", newWorkspaceRepo(t))
	synctest.Test(t, func(t *testing.T) {
		svc := NewWithDeps(Deps{Store: store, OverlapNudger: &recordingOverlapNudger{}})
		svc.overlapRadarPollInterval = time.Hour
		changes := make(chan struct{})
		svc.overlapWatch = func(context.Context, ...string) (workspacewatch.Subscription, error) {
			return workspacewatch.Subscription{Changes: changes}, nil
		}
		startOverlapRadar(t, svc)
		waitForOverlapScan(t, store)
		synctest.Wait()
		for burst := 1; burst <= 2; burst++ {
			before := store.listCalls("demo")
			started := time.Now()
			for event := range 50 {
				if event == 25 {
					time.Sleep(time.Second)
				}
				changes <- struct{}{}
			}
			time.Sleep(13 * time.Second)
			synctest.Wait()
			if got := store.listCalls("demo") - before; got != 0 {
				t.Fatalf("burst %d scans before 15s = %d, want 0", burst, got)
			}
			time.Sleep(time.Second)
			synctest.Wait()
			got := store.listCalls("demo") - before
			t.Logf("burst %d: 50 delivered events within 1s, scans after %v = %d", burst, time.Since(started), got)
			if got != 1 {
				t.Fatalf("burst %d scans at first-event deadline = %d, want 1", burst, got)
			}
		}
	})
}

func TestRunProjectOverlapNoticeRadarClearsPendingChangeAfterFullScan(t *testing.T) {
	for _, trigger := range []string{"poll", "retry", "refresh"} {
		t.Run(trigger, func(t *testing.T) {
			store := newMemoryOverlapNoticeStore()
			store.listNoticeCh = make(chan struct{}, 16)
			store.projects["demo"] = domain.ProjectRecord{ID: "demo"}
			first, second := newWorkspaceRepo(t), newWorkspaceRepo(t)
			store.sessions["demo-a"] = overlapSession("demo-a", first)
			store.sessions["demo-b"] = overlapSession("demo-b", second)
			nudger := &recordingOverlapNudger{}
			if trigger == "retry" {
				writeWorkspaceFile(t, first, "shared.go", "first\n")
				writeWorkspaceFile(t, second, "shared.go", "second\n")
				nudger.outcomes = map[domain.SessionID][]sessionguard.Outcome{
					"demo-a": {sessionguard.SuppressedBusy, sessionguard.Sent},
				}
			}
			synctest.Test(t, func(t *testing.T) {
				svc := NewWithDeps(Deps{Store: store, OverlapNudger: nudger})
				svc.overlapRadarPollInterval = time.Hour
				svc.overlapNoticeRetryDelay = 10 * time.Second
				if trigger == "poll" {
					svc.overlapRadarPollInterval = 10 * time.Second
				}
				changes := make(chan struct{})
				svc.overlapWatch = func(context.Context, ...string) (workspacewatch.Subscription, error) {
					return workspacewatch.Subscription{Changes: changes}, nil
				}
				stop := startOverlapRadar(t, svc)
				waitForOverlapScan(t, store)
				synctest.Wait()
				changes <- struct{}{}
				if trigger == "refresh" {
					svc.SignalProjectOverlapRadar("demo")
					synctest.Wait()
					if got := store.listCalls("demo"); got != 2 {
						t.Fatalf("scans immediately after refresh = %d, want 2", got)
					}
				}
				time.Sleep(10 * time.Second)
				synctest.Wait()
				if got := store.listCalls("demo"); got != 2 {
					t.Fatalf("scans after %s = %d, want initial + full scan", trigger, got)
				}
				time.Sleep(5 * time.Second)
				synctest.Wait()
				if got := store.listCalls("demo"); got != 2 {
					t.Fatalf("scans after old metadata deadline = %d, want 2", got)
				}
				t.Logf("%s: 2 scans through old metadata deadline, no redundant scan", trigger)
				if trigger == "poll" {
					time.Sleep(5 * time.Second)
					synctest.Wait()
					if got := store.listCalls("demo"); got != 3 {
						t.Fatalf("scans after next poll = %d, want 3", got)
					}
				}
				changes <- struct{}{}
				stop()
				time.Sleep(15 * time.Second)
				synctest.Wait()
				want := 2
				if trigger == "poll" {
					want = 3
				}
				if got := store.listCalls("demo"); got != want {
					t.Fatalf("scans after cancellation = %d, want %d", got, want)
				}
			})
		})
	}
}

func TestRunProjectOverlapNoticeRadarKeepsRebuildIndependentOfPendingChanges(t *testing.T) {
	for _, failure := range []string{"partial", "degraded", "closed"} {
		t.Run(failure, func(t *testing.T) {
			store := newMemoryOverlapNoticeStore()
			store.listNoticeCh = make(chan struct{}, 32)
			store.projects["demo"] = domain.ProjectRecord{ID: "demo"}
			store.sessions["demo-a"] = overlapSession("demo-a", newWorkspaceRepo(t))
			store.sessions["demo-b"] = overlapSession("demo-b", newWorkspaceRepo(t))
			synctest.Test(t, func(t *testing.T) {
				svc := NewWithDeps(Deps{Store: store, OverlapNudger: &recordingOverlapNudger{}})
				svc.overlapRadarPollInterval = 4 * time.Second
				svc.overlapNoticeRetryDelay = 10 * time.Second
				changes, degraded := make(chan struct{}), make(chan struct{})
				var watches atomic.Int32
				svc.overlapWatch = func(context.Context, ...string) (workspacewatch.Subscription, error) {
					attempt := watches.Add(1)
					subscription := workspacewatch.Subscription{Changes: changes, Degraded: degraded}
					if failure == "partial" && attempt == 1 {
						subscription.RootErrors = []error{fs.ErrPermission}
					}
					return subscription, nil
				}
				startOverlapRadar(t, svc)
				waitForOverlapScan(t, store)
				synctest.Wait()
				changes <- struct{}{}
				if failure == "degraded" {
					degraded <- struct{}{}
				}
				if failure == "closed" {
					close(changes)
				}
				synctest.Wait()
				for range 9 {
					time.Sleep(time.Second)
					if failure != "closed" {
						changes <- struct{}{}
					}
				}
				synctest.Wait()
				if watches.Load() != 1 || store.listCalls("demo") != 3 {
					t.Fatalf("before rebuild: watches = %d, scans = %d, want 1 watch and initial + 2 polls", watches.Load(), store.listCalls("demo"))
				}
				time.Sleep(time.Second)
				synctest.Wait()
				if watches.Load() != 2 || store.listCalls("demo") != 4 {
					t.Fatalf("at rebuild: watches = %d, scans = %d, want 2 watches and 4 scans", watches.Load(), store.listCalls("demo"))
				}
				t.Logf("%s: 2 polls and 1 rebuild within pending metadata window", failure)
			})
		})
	}
}

// An edit that is not staged touches neither HEAD nor the index, so only the
// poll can find it.
func TestRunProjectOverlapNoticeRadarFindsUnstagedOverlapByPoll(t *testing.T) {
	first := newWorkspaceRepo(t)
	second := newWorkspaceRepo(t)
	writeWorkspaceFile(t, first, "shared.go", "first\n")
	store := newMemoryOverlapNoticeStore()
	store.listNoticeCh = make(chan struct{}, 1)
	store.projects["demo"] = domain.ProjectRecord{ID: "demo"}
	store.sessions["demo-a"] = overlapSession("demo-a", first)
	store.sessions["demo-b"] = overlapSession("demo-b", second)
	nudger := &recordingOverlapNudger{callCh: make(chan overlapNudgeCall, 2)}
	svc := NewWithDeps(Deps{Store: store, OverlapNudger: nudger})
	svc.overlapRadarPollInterval = 50 * time.Millisecond
	stop := startOverlapRadar(t, svc)

	waitForOverlapScan(t, store)
	writeWorkspaceFile(t, second, "shared.go", "second\n")
	waitForOverlapNudges(t, nudger, 2, "the poll did not find an unstaged overlap")
	stop()
	if len(store.notices) != 2 {
		t.Fatalf("notices = %+v, want both directions", store.notices)
	}
}

// A watch that fails for lack of file descriptors must not be retried every
// retry delay: each attempt takes the daemon's last free descriptors, and the
// lock and database opens that land in that window fail. The poll keeps
// finding overlaps while the watch is backed off.
func TestRunProjectOverlapNoticeRadarBacksOffAfterDescriptorExhaustion(t *testing.T) {
	first := newWorkspaceRepo(t)
	second := newWorkspaceRepo(t)
	writeWorkspaceFile(t, first, "shared.go", "first\n")
	store := newMemoryOverlapNoticeStore()
	store.listNoticeCh = make(chan struct{}, 1)
	store.projects["demo"] = domain.ProjectRecord{ID: "demo"}
	store.sessions["demo-a"] = overlapSession("demo-a", first)
	store.sessions["demo-b"] = overlapSession("demo-b", second)
	nudger := &recordingOverlapNudger{callCh: make(chan overlapNudgeCall, 2)}
	svc := NewWithDeps(Deps{Store: store, OverlapNudger: nudger})
	svc.overlapNoticeRetryDelay = 10 * time.Millisecond
	svc.overlapRadarPollInterval = 50 * time.Millisecond
	svc.overlapRadarBackoffBase = 300 * time.Millisecond
	svc.overlapRadarBackoffMax = 600 * time.Millisecond
	attempts := make(chan time.Time, 8)
	svc.overlapWatch = func(context.Context, ...string) (workspacewatch.Subscription, error) {
		attempts <- time.Now()
		return workspacewatch.Subscription{}, fmt.Errorf("create git metadata watcher: %w", syscall.EMFILE)
	}
	stop := startOverlapRadar(t, svc)

	waitForOverlapScan(t, store)
	writeWorkspaceFile(t, second, "shared.go", "second\n")
	waitForOverlapNudges(t, nudger, 2, "the poll did not find an overlap while the watch was backed off")

	var times []time.Time
	for len(times) < 3 {
		select {
		case at := <-attempts:
			times = append(times, at)
		case <-time.After(5 * time.Second):
			t.Fatalf("watch attempts = %d, want 3", len(times))
		}
	}
	stop()
	// Without backoff the radar retried every retry delay (10ms here).
	if gap := times[1].Sub(times[0]); gap < 250*time.Millisecond {
		t.Fatalf("second attempt came %v after the first, want the 300ms backoff", gap)
	}
	if gap := times[2].Sub(times[1]); gap < 550*time.Millisecond {
		t.Fatalf("third attempt came %v after the second, want the doubled 600ms backoff", gap)
	}
}

// Session and config changes refresh the radar worker. A burst of them during
// the descriptor backoff must not retry the watch that ran out of
// descriptors; the poll keeps reconciling until the backoff ends.
func TestRunProjectOverlapNoticeRadarKeepsDescriptorBackoffAcrossRefreshes(t *testing.T) {
	first := newWorkspaceRepo(t)
	second := newWorkspaceRepo(t)
	store := newMemoryOverlapNoticeStore()
	store.listNoticeCh = make(chan struct{}, 1)
	store.projects["demo"] = domain.ProjectRecord{ID: "demo"}
	store.sessions["demo-a"] = overlapSession("demo-a", first)
	store.sessions["demo-b"] = overlapSession("demo-b", second)
	svc := NewWithDeps(Deps{Store: store, OverlapNudger: &recordingOverlapNudger{}})
	svc.overlapNoticeRetryDelay = 10 * time.Millisecond
	svc.overlapRadarPollInterval = 30 * time.Millisecond
	svc.overlapRadarBackoffBase = 500 * time.Millisecond
	svc.overlapRadarBackoffMax = 500 * time.Millisecond
	attempts := make(chan time.Time, 16)
	svc.overlapWatch = func(context.Context, ...string) (workspacewatch.Subscription, error) {
		attempts <- time.Now()
		return workspacewatch.Subscription{}, fmt.Errorf("create git metadata watcher: %w", syscall.EMFILE)
	}
	startOverlapRadar(t, svc)

	var firstAttempt time.Time
	select {
	case firstAttempt = <-attempts:
	case <-time.After(5 * time.Second):
		t.Fatal("radar did not attempt a watch")
	}
	waitForOverlapScan(t, store)
	reconcilesBefore := store.listCalls("demo")
	// Refresh at least once, then until well inside the backoff. The initial
	// scan may already have outlasted that window on a slow runner.
	refreshUntil := firstAttempt.Add(400 * time.Millisecond)
	for {
		svc.SignalProjectOverlapRadar("demo")
		if !time.Now().Before(refreshUntil) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Refreshes and the poll keep scanning while the watch is backed off.
	for deadline := time.Now().Add(5 * time.Second); store.listCalls("demo") <= reconcilesBefore; {
		if time.Now().After(deadline) {
			t.Fatalf("no scan after %d while the watch was backed off: refreshes and the poll must keep scanning", reconcilesBefore)
		}
		time.Sleep(5 * time.Millisecond)
	}
	expectRetryAfterBackoff(t, attempts, firstAttempt, 500*time.Millisecond)
}

// expectRetryAfterBackoff waits for the next watch attempt and fails if it
// came before the backoff that started at failed ended. An attempt already
// queued is judged by when it ran, so a slow test is not mistaken for an
// early retry.
func expectRetryAfterBackoff(t *testing.T, attempts <-chan time.Time, failed time.Time, backoff time.Duration) {
	t.Helper()
	select {
	case at := <-attempts:
		// Timers may fire a little early relative to the recorded failure.
		if gap := at.Sub(failed); gap < backoff-50*time.Millisecond {
			t.Fatalf("watch retried %v after descriptors ran out, inside the %v backoff", gap, backoff)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the watch was not retried after the backoff ended")
	}
}

// A project that drops below two sessions loses its radar worker and gets a
// new one when a second session returns. The new worker must keep the
// descriptor backoff instead of retrying the watch at once.
func TestRunProjectOverlapNoticeRadarKeepsDescriptorBackoffAcrossWorkerRestart(t *testing.T) {
	first := newWorkspaceRepo(t)
	second := newWorkspaceRepo(t)
	store := newMemoryOverlapNoticeStore()
	store.listNoticeCh = make(chan struct{}, 1)
	store.projects["demo"] = domain.ProjectRecord{ID: "demo"}
	store.sessions["demo-a"] = overlapSession("demo-a", first)
	store.sessions["demo-b"] = overlapSession("demo-b", second)
	svc := NewWithDeps(Deps{Store: store, OverlapNudger: &recordingOverlapNudger{}})
	// No timer-driven scans: sessions change only while the radar is idle.
	svc.overlapRadarPollInterval = time.Hour
	svc.overlapNoticeRetryDelay = 10 * time.Millisecond
	svc.overlapRadarBackoffBase = 800 * time.Millisecond
	svc.overlapRadarBackoffMax = 800 * time.Millisecond
	attempts := make(chan time.Time, 16)
	svc.overlapWatch = func(context.Context, ...string) (workspacewatch.Subscription, error) {
		attempts <- time.Now()
		return workspacewatch.Subscription{}, fmt.Errorf("create git metadata watcher: %w", syscall.EMFILE)
	}
	startOverlapRadar(t, svc)

	var firstAttempt time.Time
	select {
	case firstAttempt = <-attempts:
	case <-time.After(5 * time.Second):
		t.Fatal("radar did not attempt a watch")
	}
	waitForOverlapScan(t, store)

	setTerminated := func(terminated bool) {
		session := store.sessions["demo-b"]
		session.IsTerminated = terminated
		store.sessions["demo-b"] = session
		svc.SignalProjectOverlapRadarSession("demo")
		// Dropping below two clears the project's rows, and a new worker
		// scans; either way the radar lists the project's notices.
		waitForOverlapScan(t, store)
	}
	setTerminated(true)
	setTerminated(false)
	// The restarted worker's first attempt must wait out the backoff.
	expectRetryAfterBackoff(t, attempts, firstAttempt, 800*time.Millisecond)
}

// syncWorkers does not wait for a retired worker. A replacement that starts
// while the retired worker is still inside watch setup must wait for it to
// record its outcome, not start a second watch with an empty deadline.
func TestRunProjectOverlapNoticeRadarSerializesWatchAttemptsAcrossWorkerRestart(t *testing.T) {
	first := newWorkspaceRepo(t)
	second := newWorkspaceRepo(t)
	store := newMemoryOverlapNoticeStore()
	store.listNoticeCh = make(chan struct{}, 1)
	store.projects["demo"] = domain.ProjectRecord{ID: "demo"}
	store.sessions["demo-a"] = overlapSession("demo-a", first)
	store.sessions["demo-b"] = overlapSession("demo-b", second)
	svc := NewWithDeps(Deps{Store: store, OverlapNudger: &recordingOverlapNudger{}})
	svc.overlapRadarPollInterval = time.Hour
	svc.overlapNoticeRetryDelay = 10 * time.Millisecond
	svc.overlapRadarBackoffBase = 800 * time.Millisecond
	svc.overlapRadarBackoffMax = 800 * time.Millisecond
	entered := make(chan time.Time, 16)
	release := make(chan struct{})
	var calls atomic.Int32
	svc.overlapWatch = func(context.Context, ...string) (workspacewatch.Subscription, error) {
		entered <- time.Now()
		if calls.Add(1) == 1 {
			<-release // setup is slow, and outlives its worker
		}
		return workspacewatch.Subscription{}, fmt.Errorf("create git metadata watcher: %w", syscall.EMFILE)
	}
	startOverlapRadar(t, svc)
	// Registered after the radar's stop, so it runs first: a failing test
	// must release the blocked setup or stopping the radar would hang.
	var releaseOnce sync.Once
	releaseSetup := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseSetup)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("radar did not attempt a watch")
	}

	setTerminated := func(terminated bool) {
		session := store.sessions["demo-b"]
		session.IsTerminated = terminated
		store.sessions["demo-b"] = session
		svc.SignalProjectOverlapRadarSession("demo")
	}
	// Retire the worker while its watch setup is blocked: dropping below two
	// sessions clears the project's rows, which lists its notices.
	setTerminated(true)
	waitForOverlapScan(t, store)
	// A replacement starts when the second session returns.
	setTerminated(false)
	select {
	case at := <-entered:
		t.Fatalf("the replacement worker started a watch at %v while the retired worker's setup was still running", at)
	case <-time.After(300 * time.Millisecond):
	}

	released := time.Now()
	releaseSetup()
	// The retired worker records EMFILE; the replacement must honour it.
	expectRetryAfterBackoff(t, entered, released, 800*time.Millisecond)
}

// When some roots cannot be watched for a reason other than running out of
// descriptors, the roots that were watched keep reporting changes until the
// backed-off rebuild.
func TestRunProjectOverlapNoticeRadarKeepsWatchedRootsOnPartialFailure(t *testing.T) {
	first := newWorkspaceRepo(t)
	second := newWorkspaceRepo(t)
	writeWorkspaceFile(t, first, "shared.go", "first\n")
	store := newMemoryOverlapNoticeStore()
	store.listNoticeCh = make(chan struct{}, 1)
	store.projects["demo"] = domain.ProjectRecord{ID: "demo"}
	store.sessions["demo-a"] = overlapSession("demo-a", first)
	store.sessions["demo-b"] = overlapSession("demo-b", second)
	nudger := &recordingOverlapNudger{callCh: make(chan overlapNudgeCall, 2)}
	svc := NewWithDeps(Deps{Store: store, OverlapNudger: nudger})
	svc.overlapRadarChangeDelay = 10 * time.Millisecond
	// Other failures are rebuilt after the retry delay; keep it out of reach so
	// only the kept watch can deliver.
	svc.overlapNoticeRetryDelay = time.Minute
	var (
		mu      sync.Mutex
		watches int
	)
	svc.overlapWatch = func(ctx context.Context, paths ...string) (workspacewatch.Subscription, error) {
		mu.Lock()
		watches++
		mu.Unlock()
		subscription, err := workspacewatch.WatchGitMetadata(ctx, paths...)
		subscription.RootErrors = append(subscription.RootErrors, fmt.Errorf("watch git metadata for another worktree: %w", fs.ErrPermission))
		return subscription, err
	}
	stop := startOverlapRadar(t, svc)

	waitForOverlapScan(t, store)
	writeWorkspaceFile(t, second, "shared.go", "second\n")
	runGit(t, second, "add", "shared.go")
	// The poll runs every 30s by default, so only the kept watch can deliver.
	waitForOverlapNudges(t, nudger, 2, "the watched roots stopped reporting after a partial watch failure")
	stop()
	mu.Lock()
	defer mu.Unlock()
	if watches != 1 {
		t.Fatalf("watch attempts = %d, want 1 within the retry delay", watches)
	}
}

// Changes from the roots that are watched must not postpone rewatching a root
// that failed: with one root failing and another staging changes faster than
// the retry delay, the failed root was never rewatched and stayed poll-only.
func TestRunProjectOverlapNoticeRadarRewatchesFailedRootWhileOthersKeepChanging(t *testing.T) {
	first := newWorkspaceRepo(t)
	second := newWorkspaceRepo(t)
	store := newMemoryOverlapNoticeStore()
	store.listNoticeCh = make(chan struct{}, 1)
	store.projects["demo"] = domain.ProjectRecord{ID: "demo"}
	store.sessions["demo-a"] = overlapSession("demo-a", first)
	store.sessions["demo-b"] = overlapSession("demo-b", second)
	svc := NewWithDeps(Deps{Store: store, OverlapNudger: &recordingOverlapNudger{}})
	svc.overlapNoticeRetryDelay = 300 * time.Millisecond
	rewatched := make(chan struct{})
	var (
		mu      sync.Mutex
		watches int
	)
	svc.overlapWatch = func(ctx context.Context, paths ...string) (workspacewatch.Subscription, error) {
		mu.Lock()
		watches++
		attempt := watches
		mu.Unlock()
		if attempt > 1 {
			close(rewatched)
			return workspacewatch.WatchGitMetadata(ctx, paths...)
		}
		// Watch only the first worktree; the second "failed".
		subscription, err := workspacewatch.WatchGitMetadata(ctx, first)
		subscription.RootErrors = append(subscription.RootErrors, fmt.Errorf("watch git metadata for %s: %w", second, fs.ErrPermission))
		return subscription, err
	}
	startOverlapRadar(t, svc)
	waitForOverlapScan(t, store)

	// Stage a change in the watched worktree every 50ms.
	staging := make(chan struct{})
	stagingDone := make(chan struct{})
	go func() {
		defer close(stagingDone)
		for i := 0; ; i++ {
			select {
			case <-staging:
				return
			case <-time.After(50 * time.Millisecond):
			}
			name := fmt.Sprintf("churn-%03d.md", i)
			if os.WriteFile(filepath.Join(first, name), []byte("x\n"), 0o644) == nil {
				_ = exec.Command("git", "-C", first, "add", name).Run()
			}
		}
	}()
	defer func() {
		close(staging)
		<-stagingDone
	}()

	select {
	case <-rewatched:
	case <-time.After(3 * time.Second):
		t.Fatal("the failed root was not rewatched while the watched root kept changing")
	}
}

// A partial watch reported with descriptor exhaustion is released at once,
// not held through the backoff; the poll keeps finding overlaps.
func TestRunProjectOverlapNoticeRadarReleasesPartialWatchWhenDescriptorsRunOut(t *testing.T) {
	first := newWorkspaceRepo(t)
	second := newWorkspaceRepo(t)
	writeWorkspaceFile(t, first, "shared.go", "first\n")
	store := newMemoryOverlapNoticeStore()
	store.listNoticeCh = make(chan struct{}, 1)
	store.projects["demo"] = domain.ProjectRecord{ID: "demo"}
	store.sessions["demo-a"] = overlapSession("demo-a", first)
	store.sessions["demo-b"] = overlapSession("demo-b", second)
	nudger := &recordingOverlapNudger{callCh: make(chan overlapNudgeCall, 2)}
	svc := NewWithDeps(Deps{Store: store, OverlapNudger: nudger})
	svc.overlapNoticeRetryDelay = 10 * time.Millisecond
	svc.overlapRadarPollInterval = 50 * time.Millisecond
	svc.overlapRadarBackoffBase = time.Minute
	released := make(chan struct{})
	var (
		mu      sync.Mutex
		watches int
	)
	svc.overlapWatch = func(ctx context.Context, paths ...string) (workspacewatch.Subscription, error) {
		mu.Lock()
		watches++
		mu.Unlock()
		subscription, err := workspacewatch.WatchGitMetadata(ctx, paths...)
		subscription.RootErrors = append(subscription.RootErrors, fmt.Errorf("watch git metadata for another worktree: %w", syscall.EMFILE))
		go func() {
			<-ctx.Done()
			close(released)
		}()
		return subscription, err
	}
	stop := startOverlapRadar(t, svc)

	select {
	case <-released:
	case <-time.After(3 * time.Second):
		t.Fatal("the radar held a partial watch after descriptors ran out")
	}
	waitForOverlapScan(t, store)
	writeWorkspaceFile(t, second, "shared.go", "second\n")
	waitForOverlapNudges(t, nudger, 2, "the poll did not find an overlap after the partial watch was released")
	stop()
	mu.Lock()
	defer mu.Unlock()
	if watches != 1 {
		t.Fatalf("watch attempts = %d, want 1 within the backoff", watches)
	}
}

// openDescriptorCount counts this process's open file descriptors.
func openDescriptorCount(t *testing.T) (int, bool) {
	t.Helper()
	dir, err := os.Open("/dev/fd")
	if err != nil {
		return 0, false
	}
	defer func() { _ = dir.Close() }()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return 0, false
	}
	return len(names), true
}

// settledDescriptorCount is the smallest of a few samples, so the pipes of a
// Git command that happens to be running do not count.
func settledDescriptorCount(t *testing.T) int {
	t.Helper()
	least := -1
	for range 5 {
		if count, _ := openDescriptorCount(t); least < 0 || count < least {
			least = count
		}
		time.Sleep(20 * time.Millisecond)
	}
	return least
}

// TestRunProjectOverlapNoticeRadarDescriptorsStayFlatAcrossManyReconciles is
// the regression test for a daemon that ran out of file descriptors: the radar
// held one descriptor per file of every worktree in a project, so a project of
// 25 worktrees of 18,000 files each could never fit, and every retry took the
// rest. The radar must hold a few descriptors per worktree, independent of the
// files in it, and the count must not grow across reconcile cycles.
func TestRunProjectOverlapNoticeRadarDescriptorsStayFlatAcrossManyReconciles(t *testing.T) {
	const (
		worktrees = 8
		files     = 300
		cycles    = 25
	)
	if _, ok := openDescriptorCount(t); !ok {
		t.Skip("descriptor counting is unavailable on this platform")
	}
	store := newMemoryOverlapNoticeStore()
	store.projects["demo"] = domain.ProjectRecord{ID: "demo"}
	repos := make([]string, 0, worktrees)
	for i := range worktrees {
		repo := newWorkspaceRepo(t)
		for f := range files {
			writeWorkspaceFile(t, repo, fmt.Sprintf("pkg/dir-%02d/file-%03d.go", f%15, f), "package dir\n")
		}
		runGit(t, repo, "add", ".")
		runGit(t, repo, "commit", "-q", "-m", "fill")
		id := domain.SessionID(fmt.Sprintf("demo-%02d", i))
		store.sessions[id] = overlapSession(id, repo)
		repos = append(repos, repo)
	}
	svc := NewWithDeps(Deps{Store: store, OverlapNudger: &recordingOverlapNudger{}})
	svc.overlapRadarChangeDelay = 10 * time.Millisecond
	// Drive every reconcile through the metadata watch instead of the poll, so
	// each sample is taken while no Git command is running.
	svc.overlapRadarPollInterval = time.Hour
	baseline := settledDescriptorCount(t)
	stop := startOverlapRadar(t, svc)

	waitForReconciles := func(want int) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for store.listCalls("demo") < want {
			if time.Now().After(deadline) {
				t.Fatalf("radar ran %d reconciles, want %d", store.listCalls("demo"), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	reconcileAfterStaging := func(cycle int) {
		t.Helper()
		before := store.listCalls("demo")
		repo := repos[cycle%worktrees]
		writeWorkspaceFile(t, repo, fmt.Sprintf("notes/cycle-%02d.md", cycle), "x\n")
		runGit(t, repo, "add", ".")
		waitForReconciles(before + 1)
	}
	// One staged change can raise more than one metadata edge, and a second
	// reconcile's Git commands would be counted. Sample once none has started
	// for a while.
	idleDescriptorCount := func() int {
		t.Helper()
		for {
			seen := store.listCalls("demo")
			time.Sleep(150 * time.Millisecond)
			if store.listCalls("demo") == seen {
				return settledDescriptorCount(t)
			}
		}
	}
	waitForReconciles(1)
	reconcileAfterStaging(0)
	early := idleDescriptorCount()
	if held, limit := early-baseline, worktrees*25; held > limit {
		t.Fatalf("radar over %d worktrees of %d files holds %d descriptors, want at most %d", worktrees, files, held, limit)
	}
	for cycle := 1; cycle <= cycles; cycle++ {
		reconcileAfterStaging(cycle)
	}
	late := idleDescriptorCount()
	if late > early+3 {
		t.Fatalf("descriptors grew from %d to %d across %d reconciles", early, late, store.listCalls("demo"))
	}
	stop()
	// The watch closes asynchronously after the radar returns.
	deadline := time.Now().Add(5 * time.Second)
	after := settledDescriptorCount(t)
	for after > baseline && time.Now().Before(deadline) {
		after = settledDescriptorCount(t)
	}
	if after > baseline {
		t.Fatalf("descriptors after the radar stopped = %d, want the %d baseline", after, baseline)
	}
}

func TestProjectOverlapRadarRebuildBackoff(t *testing.T) {
	svc := &Service{}
	for exhausted, want := range []time.Duration{0, time.Minute, 2 * time.Minute, 4 * time.Minute, 5 * time.Minute, 5 * time.Minute} {
		if got := svc.projectOverlapRadarRebuildBackoff(exhausted); got != want {
			t.Fatalf("backoff after %d exhausted attempts = %v, want %v", exhausted, got, want)
		}
	}
}

func TestRunProjectOverlapNoticeRadarFindsColdEditDuringLivePolling(t *testing.T) {
	store := newMemoryOverlapNoticeStore()
	store.listNoticeCh = make(chan struct{}, 64)
	store.projects["demo"] = domain.ProjectRecord{ID: "demo"}
	first, second, cold := newWorkspaceRepo(t), newWorkspaceRepo(t), newWorkspaceRepo(t)
	unknown := overlapSession("demo-d", newWorkspaceRepo(t))
	unknown.Activity.State = domain.ActivityExited
	store.sessions[unknown.ID] = unknown
	store.sessions["demo-a"] = overlapSession("demo-a", first)
	store.sessions["demo-b"] = overlapSession("demo-b", second)
	stopped := overlapSession("demo-c", cold)
	stopped.Activity.State = domain.ActivityExited
	stopped.Metadata.RuntimeLaunchID = "stopped-launch"
	stopped.Metadata.RuntimeReleasedLaunchID = stopped.Metadata.RuntimeLaunchID
	store.sessions[stopped.ID] = stopped

	synctest.Test(t, func(t *testing.T) {
		nudger := &recordingOverlapNudger{callCh: make(chan overlapNudgeCall, 12)}
		svc := NewWithDeps(Deps{Store: store, OverlapNudger: nudger})
		degraded := make(chan struct{}, 1)
		svc.overlapWatch = func(context.Context, ...string) (workspacewatch.Subscription, error) {
			return workspacewatch.Subscription{Changes: make(chan struct{}), Degraded: degraded}, nil
		}
		startOverlapRadar(t, svc)
		waitForOverlapScan(t, store)
		writeWorkspaceFile(t, first, "README.md", "live edit\n")
		writeWorkspaceFile(t, cold, "README.md", "unstaged edit after warmup\n")
		writeWorkspaceFile(t, first, "live.go", "first\n")
		writeWorkspaceFile(t, second, "live.go", "second\n")
		writeWorkspaceFile(t, second, "unknown.go", "live edit\n")
		writeWorkspaceFile(t, unknown.Metadata.WorkspacePath, "unknown.go", "unverified exit\n")

		time.Sleep(30 * time.Second)
		waitForOverlapScan(t, store)
		waitForOverlapNudges(t, nudger, 4, "live or unknown-liveness overlap missed the fast poll")
		synctest.Wait()
		if len(nudger.callCh) != 0 {
			t.Fatal("unchanged metadata on a stopped worktree should defer its scan")
		}

		result, err := svc.ProjectOverlaps(context.Background(), "demo")
		if err != nil || len(result.Overlaps) != 3 {
			t.Fatalf("explicit overlap missed the unstaged edit: %+v, %v", result, err)
		}
		time.Sleep(3*time.Minute + 30*time.Second)
		synctest.Wait()
		waitForOverlapNudges(t, nudger, 2, "cold overlap missed the five-minute bound during live polling")
		if got := len(nudger.calls); got != 6 {
			t.Fatalf("directed notices = %d, want 6", got)
		}

		writeWorkspaceFile(t, second, "src/app.go", "live edit\n")
		writeWorkspaceFile(t, cold, "src/app.go", "unstaged edit immediately after a cold pass\n")
		time.Sleep(30 * time.Second)
		synctest.Wait()
		if len(nudger.callCh) != 0 {
			t.Fatal("fast poll rescanned the stopped worktree")
		}
		time.Sleep(3*time.Minute + 30*time.Second)
		synctest.Wait()
		waitForOverlapNudges(t, nudger, 2, "edit immediately after a cold pass missed the next cold pass")

		writeWorkspaceFile(t, unknown.Metadata.WorkspacePath, ".gitignore", "live edit\n")
		writeWorkspaceFile(t, cold, ".gitignore", "cold edit\n")
		degraded <- struct{}{}
		synctest.Wait()
		time.Sleep(30 * time.Second)
		synctest.Wait()
		waitForOverlapNudges(t, nudger, 2, "degraded watch did not get fast poll coverage")
	})
}

func TestRunProjectOverlapNoticeRadarRefreshesColdCandidates(t *testing.T) {
	for _, tc := range []struct {
		name     string
		borrowed bool
	}{
		{name: "live borrowing chat", borrowed: true},
		{name: "stale cold path"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newWorkspaceOverlapNoticeStore(t)
			store.listNoticeCh = make(chan struct{}, 8)
			cold := store.sessions["demo-a"]
			cold.Activity.State = domain.ActivityExited
			cold.Metadata.RuntimeLaunchID = "released"
			cold.Metadata.RuntimeReleasedLaunchID = "released"
			store.sessions[cold.ID] = cold
			liveRoot := store.sessions["demo-b"].Metadata.WorkspacePath
			if tc.borrowed {
				child := overlapSession("demo-c", "")
				child.Kind = domain.KindSubagent
				child.Mode = domain.SessionModeChat
				child.ParentSessionID = cold.ID
				store.sessions[child.ID] = child
			} else {
				writeWorkspaceFile(t, cold.Metadata.WorkspacePath, "README.md", "old unstaged edit\n")
			}

			synctest.Test(t, func(t *testing.T) {
				nudger := &recordingOverlapNudger{callCh: make(chan overlapNudgeCall, 8)}
				svc := NewWithDeps(Deps{Store: store, OverlapNudger: nudger})
				svc.overlapWatch = func(context.Context, ...string) (workspacewatch.Subscription, error) {
					return workspacewatch.Subscription{Changes: make(chan struct{})}, nil
				}
				startOverlapRadar(t, svc)
				waitForOverlapScan(t, store)
				if tc.borrowed {
					writeWorkspaceFile(t, cold.Metadata.WorkspacePath, "README.md", "borrowing chat edit\n")
				} else {
					writeWorkspaceFile(t, cold.Metadata.WorkspacePath, "README.md", "hello\n")
				}
				writeWorkspaceFile(t, liveRoot, "README.md", "new live edit\n")
				time.Sleep(30 * time.Second)
				synctest.Wait()
				if !tc.borrowed {
					if len(nudger.callCh) != 0 {
						t.Fatal("an undone cold change generated a false collision notice")
					}
					return
				}
				waitForOverlapNudges(t, nudger, 2, "borrowing chat overlap missed the fast poll")
				if len(nudger.calls) != 2 || !store.hasNotice("demo-a", "demo-b") || !store.hasNotice("demo-b", "demo-a") {
					t.Fatalf("want only the two owner/peer notices, got %+v", nudger.calls)
				}
			})
		})
	}
}

func TestProjectOverlapRadarDoesNotRevalidateForStoppedRecipient(t *testing.T) {
	store := newWorkspaceOverlapNoticeStore(t, "README.md")
	stopped := store.sessions["demo-a"]
	stopped.Activity.State = domain.ActivityExited
	stopped.Metadata.RuntimeLaunchID = "released"
	stopped.Metadata.RuntimeReleasedLaunchID = "released"
	store.sessions[stopped.ID] = stopped

	synctest.Test(t, func(t *testing.T) {
		nudger := &recordingOverlapNudger{outcomes: map[domain.SessionID][]sessionguard.Outcome{
			stopped.ID: {sessionguard.SuppressedExited},
		}}
		svc := NewWithDeps(Deps{Store: store, OverlapNudger: nudger})
		scans := newProjectOverlapScans()
		pass := overlapScanPass{
			name: "fast",
			rootsBySession: map[domain.SessionID][]string{
				"demo-a": {stopped.Metadata.WorkspacePath},
				"demo-b": {store.sessions["demo-b"].Metadata.WorkspacePath},
			},
		}
		svc.reconcileProjectOverlapNoticeRadar(context.Background(), "demo", scans, pass)
		if len(nudger.calls) != 2 || !store.hasNotice("demo-b", "demo-a") {
			t.Fatalf("initial overlap was not reconciled, got %+v", nudger.calls)
		}
		lastColdScan := scans.bySession[stopped.ID].started

		time.Sleep(30 * time.Second)
		svc.reconcileProjectOverlapNoticeRadar(context.Background(), "demo", scans, pass)
		if len(nudger.calls) != 2 || !scans.bySession[stopped.ID].started.Equal(lastColdScan) {
			t.Fatal("an undeliverable stopped direction triggered a scan or delivery retry")
		}

		resumed := stopped
		resumed.Activity.State = domain.ActivityIdle
		resumed.Metadata.RuntimeLaunchID = "resumed"
		store.sessions[stopped.ID] = resumed
		svc.reconcileProjectOverlapNoticeRadar(context.Background(), "demo", scans, pass)
		if !store.hasNotice("demo-a", "demo-b") || len(nudger.calls) != 3 {
			t.Fatalf("expected the resumed direction once, got %+v", nudger.calls)
		}
	})
}
