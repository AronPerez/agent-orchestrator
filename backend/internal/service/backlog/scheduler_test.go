package backlog

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

var t0 = time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)

type harness struct {
	store   *fakeStore
	spawner *fakeSpawner
	svc     *Service
	now     time.Time
}

func newHarness(t *testing.T, projects ...domain.ProjectRecord) *harness {
	t.Helper()
	h := &harness{store: newFakeStore(projects...), now: t0}
	h.spawner = &fakeSpawner{store: h.store}
	ids := 0
	h.svc = New(Deps{
		Store: h.store, Spawner: h.spawner,
		Clock: func() time.Time { return h.now },
		NewID: func() string { ids++; return fmt.Sprintf("%03d", ids) },
	})
	return h
}

func (h *harness) add(t *testing.T, projectID, prompt string, priority domain.BacklogPriority) domain.BacklogTask {
	t.Helper()
	task, _, err := h.svc.Enqueue(context.Background(), EnqueueInput{
		ProjectID: domain.ProjectID(projectID), Prompt: prompt, Priority: priority, CreatedBy: "human",
	})
	if err != nil {
		t.Fatalf("enqueue %s: %v", prompt, err)
	}
	return task
}

func (h *harness) tick(t *testing.T) {
	t.Helper()
	if err := h.svc.Tick(context.Background(), h.now); err != nil {
		t.Fatalf("tick: %v", err)
	}
	h.svc.WaitForLaunches()
}

// idleAll lets every live backlog session finish its turn, freeing its slot.
func (h *harness) idleAll() {
	for id := range h.store.sessions {
		h.store.setActivity(id, domain.ActivityIdle)
	}
}

func TestTickStartsInPriorityThenSequenceOrder(t *testing.T) {
	h := newHarness(t, project("p", 10, 10))
	h.add(t, "p", "normal-1", domain.BacklogNormal)
	h.add(t, "p", "low-1", domain.BacklogLow)
	h.add(t, "p", "urgent-1", domain.BacklogUrgent)
	h.add(t, "p", "normal-2", domain.BacklogNormal)
	h.add(t, "p", "high-1", domain.BacklogHigh)
	h.tick(t)
	want := []string{"urgent-1", "high-1", "normal-1", "normal-2", "low-1"}
	if got := h.spawner.prompts(); !slices.Equal(got, want) {
		t.Fatalf("start order = %v, want %v", got, want)
	}
	for _, cfg := range h.spawner.spawned {
		if cfg.Kind != domain.KindWorker || cfg.CreatedBy != domain.SessionCreatedByAutomation || !strings.HasPrefix(cfg.ClientRequestID, "backlog:") {
			t.Fatalf("spawn config = %+v, want an automatic worker with a backlog client request", cfg)
		}
	}
}

// replay runs a fixed 20-task scenario and returns each project's start order.
func replay(t *testing.T) (a, b []string) {
	h := newHarness(t, project("a", 3, 2), project("b", 2, 2))
	bands := []domain.BacklogPriority{domain.BacklogNormal, domain.BacklogHigh, domain.BacklogLow, domain.BacklogUrgent}
	for i := 0; i < 20; i++ {
		proj := "a"
		if i%3 == 0 {
			proj = "b"
		}
		h.add(t, proj, fmt.Sprintf("%s-%02d", proj, i), bands[i%len(bands)])
	}
	for step := 0; step < 30; step++ {
		h.tick(t)
		h.idleAll()
		h.now = h.now.Add(3 * time.Minute)
	}
	for _, prompt := range h.spawner.prompts() {
		if strings.HasPrefix(prompt, "a-") {
			a = append(a, prompt)
		} else {
			b = append(b, prompt)
		}
	}
	return a, b
}

func TestTickIsReplayable(t *testing.T) {
	a, b := replay(t)
	a2, b2 := replay(t)
	if len(a)+len(b) != 20 {
		t.Fatalf("started %d tasks, want all 20", len(a)+len(b))
	}
	if !slices.Equal(a, a2) || !slices.Equal(b, b2) {
		t.Fatalf("same input gave different per-project start orders:\n%v %v\n%v %v", a, b, a2, b2)
	}
}

func TestTickRespectsMaxStartsPerPass(t *testing.T) {
	h := newHarness(t, project("p", 3, 2))
	for i := 0; i < 5; i++ {
		h.add(t, "p", fmt.Sprintf("t%d", i), domain.BacklogNormal)
	}
	for i, want := range []int{2, 3, 3} {
		h.tick(t)
		if got := len(h.spawner.spawned); got != want {
			t.Fatalf("after tick %d started %d, want %d", i+1, got, want)
		}
	}
	used, limit, err := h.svc.Slots(context.Background(), "p")
	if err != nil || used != 3 || limit != 3 {
		t.Fatalf("slots = %d/%d, %v; want 3/3", used, limit, err)
	}
}

func TestEnqueueStartsOnlyQueueHeadWithCapacity(t *testing.T) {
	h := newHarness(t, project("p", 1, 1))
	h.add(t, "p", "older", domain.BacklogNormal)
	start := func(prompt string, priority domain.BacklogPriority) domain.BacklogTask {
		t.Helper()
		task, _, err := h.svc.Enqueue(t.Context(), EnqueueInput{
			ProjectID: "p", Prompt: prompt, Priority: priority, StartIfAvailable: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	if task := start("later", domain.BacklogNormal); task.Status != domain.BacklogQueued {
		t.Fatalf("later task jumped the queue: %+v", task)
	}
	if task := start("urgent", domain.BacklogUrgent); task.Status != domain.BacklogRunning || task.SessionID == nil {
		t.Fatalf("eligible task did not start: %+v", task)
	}
	if task := start("full", domain.BacklogUrgent); task.Status != domain.BacklogQueued {
		t.Fatalf("task started past the cap: %+v", task)
	}
	h.tick(t)
	if got := h.spawner.prompts(); !slices.Equal(got, []string{"urgent"}) {
		t.Fatalf("started despite cap: %v", got)
	}
}

func TestEnqueueDoesNotStartAlongsideSchedulerLaunch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, project("p", 1, 1))
		h.add(t, "p", "scheduled", domain.BacklogNormal)
		release := make(chan struct{})
		h.spawner.fail = func(ports.SpawnConfig) error {
			<-release
			return nil
		}
		if err := h.svc.Tick(t.Context(), t0); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		task, _, err := h.svc.Enqueue(t.Context(), EnqueueInput{
			ProjectID: "p", Prompt: "conditional", Priority: domain.BacklogUrgent, StartIfAvailable: true,
		})
		close(release)
		h.svc.WaitForLaunches()
		if err != nil || task.Status != domain.BacklogQueued {
			t.Fatalf("enqueue during scheduler launch: %+v, %v", task, err)
		}
		if got := h.spawner.prompts(); !slices.Equal(got, []string{"scheduled"}) {
			t.Fatalf("starts = %v, want only the scheduler task", got)
		}
	})
}

type reconcileReadStore struct {
	*fakeStore
	readOnce, claimOnce    sync.Once
	beforeRead, afterClaim func(context.Context) error
	afterRead              func(context.Context, []domain.BacklogTask) error
}

func (s *reconcileReadStore) ListActiveBacklogTasks(ctx context.Context) ([]domain.BacklogTask, error) {
	first := false
	s.readOnce.Do(func() { first = true })
	if first && s.beforeRead != nil {
		if err := s.beforeRead(ctx); err != nil {
			return nil, err
		}
	}
	rows, err := s.fakeStore.ListActiveBacklogTasks(ctx)
	if err == nil && first && s.afterRead != nil {
		err = s.afterRead(ctx, rows)
	}
	return rows, err
}

func (s *reconcileReadStore) ClaimBacklogQueueHead(ctx context.Context, project domain.ProjectID, now, lease time.Time, onlyID domain.BacklogTaskID) (domain.BacklogTask, bool, error) {
	task, ok, err := s.fakeStore.ClaimBacklogQueueHead(ctx, project, now, lease, onlyID)
	if err == nil && ok && s.afterClaim != nil {
		s.claimOnce.Do(func() { err = s.afterClaim(ctx) })
	}
	return task, ok, err
}

func waitForBacklogSignal(ctx context.Context, signal <-chan struct{}) error {
	select {
	case <-signal:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestReconcileKeepsEnqueueLaunchStartedDuringRead(t *testing.T) {
	h := newHarness(t, project("p", 1, 1))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	readEntered, claimed, copied := make(chan struct{}), make(chan struct{}), make(chan struct{})
	spawned, reconciled := make(chan struct{}), make(chan struct{})
	h.svc.store = &reconcileReadStore{
		fakeStore: h.store,
		beforeRead: func(ctx context.Context) error {
			close(readEntered)
			return waitForBacklogSignal(ctx, claimed)
		},
		afterClaim: func(ctx context.Context) error {
			close(claimed)
			return waitForBacklogSignal(ctx, copied)
		},
		afterRead: func(ctx context.Context, rows []domain.BacklogTask) error {
			if len(rows) != 1 || rows[0].Status != domain.BacklogStarting || rows[0].DispatchedAt != nil {
				t.Errorf("active read = %+v, want the claim before dispatch", rows)
			}
			close(copied)
			return waitForBacklogSignal(ctx, spawned)
		},
	}
	var spawnOnce sync.Once
	h.spawner.fail = func(ports.SpawnConfig) error {
		spawnOnce.Do(func() { close(spawned) })
		return waitForBacklogSignal(ctx, reconciled)
	}
	reconcileErr := make(chan error, 1)
	go func() {
		reconcileErr <- h.svc.Reconcile(ctx)
		close(reconciled)
	}()
	if err := waitForBacklogSignal(ctx, readEntered); err != nil {
		t.Fatal(err)
	}
	task, _, err := h.svc.Enqueue(ctx, EnqueueInput{
		ProjectID: "p", Prompt: "work", Priority: domain.BacklogNormal, StartIfAvailable: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := waitForBacklogSignal(ctx, reconciled); err != nil {
		t.Fatal(err)
	}
	if err := <-reconcileErr; err != nil {
		t.Fatal(err)
	}
	t.Logf("after enqueue: status=%s claims=%d linked=%v", task.Status, task.ClaimCount, task.SessionID != nil)
	h.tick(t)
	final := h.store.status(task.ID)
	if got := h.spawner.prompts(); !slices.Equal(got, []string{"work"}) || len(h.store.sessions) != 1 {
		t.Fatalf("after next tick: starts=%v sessions=%d claims=%d, want one launch", got, len(h.store.sessions), final.ClaimCount)
	}
	if task.Status != domain.BacklogRunning || task.SessionID == nil || final.SessionID == nil || *task.SessionID != *final.SessionID || final.Status != domain.BacklogRunning || final.ClaimCount != 1 {
		t.Fatalf("enqueue=%+v final=%+v, want the same single linked running claim", task, final)
	}
	if session, ok, err := h.store.GetSession(ctx, *final.SessionID); err != nil || !ok || session.IsTerminated || !session.ClientRequestCommitted || session.ClientRequestID != requestID(final) {
		t.Fatalf("linked session=%+v found=%v err=%v", session, ok, err)
	}
}

func TestReconcileKeepsLaunchCompletedDuringRead(t *testing.T) {
	for _, beforeDispatch := range []bool{true, false} {
		t.Run(fmt.Sprintf("before_dispatch=%v", beforeDispatch), func(t *testing.T) {
			h := newHarness(t, project("p", 1, 1))
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			started, copied, launchDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
			store := &reconcileReadStore{
				fakeStore: h.store,
				afterRead: func(ctx context.Context, rows []domain.BacklogTask) error {
					if len(rows) != 1 || rows[0].Status != domain.BacklogStarting || (rows[0].DispatchedAt == nil) != beforeDispatch {
						t.Errorf("active read = %+v, before dispatch=%v", rows, beforeDispatch)
					}
					close(copied)
					return waitForBacklogSignal(ctx, launchDone)
				},
			}
			var startOnce sync.Once
			waitForRead := func(ctx context.Context) error {
				startOnce.Do(func() { close(started) })
				return waitForBacklogSignal(ctx, copied)
			}
			if beforeDispatch {
				store.afterClaim = waitForRead
			} else {
				h.spawner.fail = func(ports.SpawnConfig) error { return waitForRead(ctx) }
			}
			h.svc.store = store
			var task domain.BacklogTask
			var enqueueErr error
			go func() {
				task, _, enqueueErr = h.svc.Enqueue(ctx, EnqueueInput{
					ProjectID: "p", Prompt: "work", Priority: domain.BacklogNormal, StartIfAvailable: true,
				})
				close(launchDone)
			}()
			if err := waitForBacklogSignal(ctx, started); err != nil {
				t.Fatal(err)
			}
			if err := h.svc.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			if err := waitForBacklogSignal(ctx, launchDone); err != nil {
				t.Fatal(err)
			}
			if enqueueErr != nil {
				t.Fatal(enqueueErr)
			}
			h.tick(t)
			final := h.store.status(task.ID)
			if got := h.spawner.prompts(); !slices.Equal(got, []string{"work"}) || len(h.store.sessions) != 1 {
				t.Fatalf("starts=%v sessions=%d, want one launch", got, len(h.store.sessions))
			}
			if final.Status != domain.BacklogRunning || final.ClaimCount != 1 || final.SessionID == nil || task.SessionID == nil || *final.SessionID != *task.SessionID {
				t.Fatalf("enqueue=%+v final=%+v, want the completed launch still linked and running", task, final)
			}
		})
	}
}

func TestReconcileKeepsExpiredLaunchReleasedDuringRead(t *testing.T) {
	for _, paused := range []bool{false, true} {
		t.Run(fmt.Sprintf("paused=%v", paused), func(t *testing.T) {
			h := newHarness(t, project("p", 1, 1))
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			started, copied, launchDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
			h.svc.store = &reconcileReadStore{
				fakeStore: h.store,
				afterRead: func(ctx context.Context, rows []domain.BacklogTask) error {
					if len(rows) != 1 || rows[0].Status != domain.BacklogStarting || rows[0].DispatchedAt == nil || rows[0].LeaseExpiresAt == nil || rows[0].LeaseExpiresAt.After(h.now) {
						t.Errorf("active read=%+v, want an expired dispatched claim", rows)
					}
					close(copied)
					return waitForBacklogSignal(ctx, launchDone)
				},
			}
			var startOnce sync.Once
			h.spawner.fail = func(ports.SpawnConfig) error {
				startOnce.Do(func() { close(started) })
				if err := waitForBacklogSignal(ctx, copied); err != nil {
					return err
				}
				if paused {
					return apierr.Conflict(autoSpawnPaused, "paused", nil)
				}
				return apierr.Internal("SPAWN_CREATE_FAILED", "create failed")
			}
			var task domain.BacklogTask
			var enqueueErr error
			go func() {
				task, _, enqueueErr = h.svc.Enqueue(ctx, EnqueueInput{
					ProjectID: "p", Prompt: "work", Priority: domain.BacklogNormal, StartIfAvailable: true,
				})
				close(launchDone)
			}()
			if err := waitForBacklogSignal(ctx, started); err != nil {
				t.Fatal(err)
			}
			h.now = t0.Add(spawnLease)
			if err := h.svc.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			if err := waitForBacklogSignal(ctx, launchDone); err != nil {
				t.Fatal(err)
			}
			if enqueueErr != nil {
				t.Fatal(enqueueErr)
			}
			current := h.store.status(task.ID)
			if task.Status != domain.BacklogQueued || current.Status != domain.BacklogQueued || current.ClaimCount != 1 || current.DispatchedAt != nil || current.SessionID != nil || current.ErrorMessage != task.ErrorMessage {
				t.Fatalf("enqueue=%+v final=%+v, want the queued launch outcome preserved", task, current)
			}
			if paused {
				if current.AttemptCount != 0 || current.NotBefore != nil || !strings.Contains(current.ErrorMessage, "paused") {
					t.Fatalf("paused task=%+v, want no failure penalty", current)
				}
			} else if current.AttemptCount != 1 || current.NotBefore == nil || !current.NotBefore.Equal(h.now.Add(retryBackoff[0])) || !strings.Contains(current.ErrorMessage, "create failed") {
				t.Fatalf("retry task=%+v, want the backoff from launch completion", current)
			}
			h.tick(t)
			final := h.store.status(task.ID)
			wantStarts := 1
			if paused {
				wantStarts = 2
			}
			if final.Status != domain.BacklogQueued || final.ClaimCount != int64(wantStarts) || final.AttemptCount != current.AttemptCount || final.ErrorMessage != current.ErrorMessage || len(h.spawner.prompts()) != wantStarts || len(h.store.sessions) != 0 {
				t.Fatalf("after next tick: task=%+v starts=%v sessions=%d", final, h.spawner.prompts(), len(h.store.sessions))
			}
		})
	}
}

func TestSlowLaunchDoesNotBlockLaterTicks(t *testing.T) {
	h := newHarness(t, project("a", 2, 2), project("b", 1, 1))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer h.svc.WaitForLaunches()
	defer cancel()
	startedA, startedB := make(chan struct{}), make(chan struct{})
	h.spawner.fail = func(cfg ports.SpawnConfig) error {
		if cfg.ProjectID == "a" {
			close(startedA)
			<-ctx.Done()
			return ctx.Err()
		}
		close(startedB)
		return nil
	}
	a := h.add(t, "a", "a-1", domain.BacklogUrgent)
	h.add(t, "a", "a-2", domain.BacklogUrgent)
	if err := h.svc.Tick(ctx, t0); err != nil {
		t.Fatal(err)
	}
	select {
	case <-startedA:
	case <-ctx.Done():
		t.Fatal("first launch never started")
	}
	h.add(t, "b", "b-1", domain.BacklogLow)
	if err := h.svc.Tick(ctx, t0.Add(spawnLease)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-startedB:
	case <-ctx.Done():
		t.Fatal("project b never started during project a's launch")
	}
	if task := h.store.status(a.ID); task.Status != domain.BacklogStarting || task.DispatchedAt == nil {
		t.Fatalf("in-flight task = %+v, want starting even after its lease", task)
	}
	if got := h.spawner.prompts(); !slices.Equal(got, []string{"a-1", "b-1"}) {
		t.Fatalf("starts = %v, want a-1 and b-1", got)
	}
}

func TestPauseProjectDrainsLaunchAndHoldsNextTask(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newHarness(t, project("a", 2, 2), project("b", 1, 1))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		started, finish := make(chan struct{}), make(chan struct{})
		h.spawner.fail = func(cfg ports.SpawnConfig) error {
			if cfg.Prompt == "first" {
				close(started)
				select {
				case <-finish:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		}
		first := h.add(t, "a", "first", domain.BacklogNormal)
		next := h.add(t, "a", "next", domain.BacklogNormal)
		if err := h.svc.Tick(ctx, h.now); err != nil {
			t.Fatal(err)
		}
		<-started

		paused := make(chan func(), 1)
		go func() {
			resume, err := h.svc.PauseProject(ctx, "a")
			if err != nil {
				t.Error(err)
			}
			paused <- resume
		}()
		synctest.Wait()
		select {
		case <-paused:
			t.Fatal("project pause returned before its launch finished")
		default:
		}
		close(finish)
		resume := <-paused
		if task := h.store.status(first.ID); task.Status != domain.BacklogRunning || task.SessionID == nil {
			t.Fatalf("task at teardown = %+v, want the settled session", task)
		}

		other := h.add(t, "b", "other project", domain.BacklogNormal)
		h.tick(t)
		if h.store.status(next.ID).ClaimCount != 0 || h.store.status(other.ID).Status != domain.BacklogRunning {
			t.Fatalf("starts = %v, want the pause to hold only project a", h.spawner.prompts())
		}
		resume()
		h.tick(t)
		if h.store.status(next.ID).Status != domain.BacklogRunning {
			t.Fatal("project stayed paused after removal guard was released")
		}
	})
}

func TestEnqueueRejectsArchivedProject(t *testing.T) {
	archived := project("p", 1, 1)
	archived.ArchivedAt = t0
	h := newHarness(t, archived)
	_, _, err := h.svc.Enqueue(t.Context(), EnqueueInput{ProjectID: "p", Prompt: "stale project"})
	var apiErr *apierr.Error
	if !errors.As(err, &apiErr) || apiErr.Code != "PROJECT_NOT_FOUND" {
		t.Fatalf("enqueue on archived project = %v, want PROJECT_NOT_FOUND", err)
	}
}

func TestShutdownRequeuesOnlyProvenPreLaunchCancellations(t *testing.T) {
	h := newHarness(t, project("a", 1, 1), project("b", 1, 1), project("c", 1, 1))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer h.svc.WaitForLaunches()
	defer cancel()
	inFlight := make(chan struct{}, 3)
	h.spawner.fail = func(cfg ports.SpawnConfig) error {
		inFlight <- struct{}{}
		<-ctx.Done()
		if cfg.ProjectID == "c" {
			return ctx.Err()
		}
		return &ports.SpawnCanceledBeforeLaunchError{Cause: ctx.Err()}
	}
	a := h.add(t, "a", "prepare a", domain.BacklogNormal)
	b := h.add(t, "b", "prepare b", domain.BacklogNormal)
	c := h.add(t, "c", "possibly launched", domain.BacklogNormal)
	if err := h.svc.Tick(ctx, h.now); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		select {
		case <-inFlight:
		case <-ctx.Done():
			t.Fatal("launch did not reach its cancellation point")
		}
	}
	cancel()
	h.svc.WaitForLaunches()
	for _, id := range []domain.BacklogTaskID{a.ID, b.ID} {
		task := h.store.status(id)
		if task.Status != domain.BacklogQueued || task.DispatchedAt != nil || task.AttemptCount != 0 || task.NotBefore != nil {
			t.Fatalf("pre-launch cancellation = %+v, want queued without retry penalty", task)
		}
	}
	if task := h.store.status(c.ID); task.Status != domain.BacklogFailed || !strings.Contains(task.ErrorMessage, "not retried") {
		t.Fatalf("unclassified cancellation = %+v, want failed without retry", task)
	}
}

func TestSlowLaunchUsesCompletionTimeAndSkipsExpiredNextTask(t *testing.T) {
	h := newHarness(t, project("p", 2, 2))
	a := h.add(t, "p", "a", domain.BacklogNormal)
	b, _, err := h.svc.Enqueue(context.Background(), EnqueueInput{
		ProjectID: "p", Prompt: "b", Priority: domain.BacklogNormal, ExpiresIn: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.spawner.fail = func(ports.SpawnConfig) error {
		h.now = t0.Add(3 * time.Minute)
		return nil
	}
	h.tick(t)
	task := h.store.status(a.ID)
	if task.StartedAt == nil || !task.StartedAt.Equal(h.now) {
		t.Fatalf("launch timestamp = %v, want completion time %v", task.StartedAt, h.now)
	}
	if task := h.store.status(b.ID); task.Status != domain.BacklogQueued || task.ClaimCount != 0 {
		t.Fatalf("task that expired during launch = %+v, want unclaimed", task)
	}
	h.tick(t)
	if task := h.store.status(b.ID); task.Status != domain.BacklogExpired {
		t.Fatalf("expired task = %+v", task)
	}
}

func TestIdleBacklogSessionFreesSlot(t *testing.T) {
	h := newHarness(t, project("p", 1, 1))
	first := h.add(t, "p", "first", domain.BacklogNormal)
	h.add(t, "p", "second", domain.BacklogNormal)
	h.tick(t)
	h.now = h.now.Add(5 * time.Minute)
	h.tick(t)
	if got := len(h.spawner.spawned); got != 1 {
		t.Fatalf("started %d while the first session is active, want 1", got)
	}
	h.store.setActivity(*h.store.status(first.ID).SessionID, domain.ActivityIdle)
	h.tick(t)
	if got := h.spawner.prompts(); !slices.Equal(got, []string{"first", "second"}) {
		t.Fatalf("after the first went idle: %v, want both started", got)
	}
	if st := h.store.status(first.ID).Status; st != domain.BacklogRunning {
		t.Fatalf("idle task status = %s, want running until its session ends", st)
	}
}

func TestLaunchGraceHoldsSlot(t *testing.T) {
	h := newHarness(t, project("p", 1, 1))
	first := h.add(t, "p", "first", domain.BacklogNormal)
	h.add(t, "p", "second", domain.BacklogNormal)
	h.tick(t)
	// A new session row reads idle before its first turn reports activity.
	h.store.setActivity(*h.store.status(first.ID).SessionID, domain.ActivityIdle)
	h.now = h.now.Add(time.Minute)
	h.tick(t)
	if got := len(h.spawner.spawned); got != 1 {
		t.Fatalf("started %d inside the launch grace, want 1", got)
	}
	h.now = h.now.Add(2 * time.Minute)
	h.tick(t)
	if got := len(h.spawner.spawned); got != 2 {
		t.Fatalf("started %d after the launch grace, want 2", got)
	}
}

func TestFullProjectDoesNotBlockOtherProjects(t *testing.T) {
	h := newHarness(t, project("a", 1, 1), project("b", 1, 1))
	h.add(t, "a", "a-1", domain.BacklogUrgent)
	h.tick(t)
	for i := 0; i < 201; i++ {
		h.add(t, "a", fmt.Sprintf("a-wait-%d", i), domain.BacklogUrgent)
	}
	h.add(t, "b", "b-1", domain.BacklogLow)
	h.tick(t)
	if got := h.spawner.prompts(); !slices.Equal(got, []string{"a-1", "b-1"}) {
		t.Fatalf("starts = %v, want b-1 to start while a is full", got)
	}
}

func TestPausedConfigHoldsProjectAndKeepsTaskQueued(t *testing.T) {
	h := newHarness(t, project("p", 3, 3))
	h.spawner.fail = func(ports.SpawnConfig) error {
		return apierr.Conflict("AUTO_SPAWN_PAUSED", "Automatic starts for this launch configuration are paused.", nil)
	}
	a := h.add(t, "p", "a", domain.BacklogNormal)
	h.add(t, "p", "b", domain.BacklogNormal)
	h.tick(t)
	if got := len(h.spawner.spawned); got != 1 {
		t.Fatalf("spawned %d, want the project held after the first pause", got)
	}
	task := h.store.status(a.ID)
	if task.Status != domain.BacklogQueued || task.AttemptCount != 0 || !strings.Contains(task.ErrorMessage, "paused") {
		t.Fatalf("paused task = %+v, want queued, no attempt counted, the pause reason kept", task)
	}
}

func TestUnstartedLaunchBacksOffThenFails(t *testing.T) {
	h := newHarness(t, project("p", 3, 3))
	h.spawner.fail = func(ports.SpawnConfig) error {
		return apierr.Internal("SPAWN_CREATE_FAILED", "spawn: create: database is locked")
	}
	a := h.add(t, "p", "a", domain.BacklogNormal)

	h.tick(t)
	task := h.store.status(a.ID)
	if task.Status != domain.BacklogQueued || task.AttemptCount != 1 || task.NotBefore == nil || !task.NotBefore.Equal(t0.Add(time.Minute)) {
		t.Fatalf("after attempt 1 = %+v, want queued with a 1 minute backoff", task)
	}
	h.tick(t)
	if got := len(h.spawner.spawned); got != 1 {
		t.Fatalf("retried inside the backoff: %d spawns", got)
	}
	h.now = t0.Add(time.Minute)
	h.tick(t)
	task = h.store.status(a.ID)
	if task.AttemptCount != 2 || task.NotBefore == nil || !task.NotBefore.Equal(h.now.Add(5*time.Minute)) {
		t.Fatalf("after attempt 2 = %+v, want a 5 minute backoff", task)
	}
	h.now = h.now.Add(5 * time.Minute)
	h.tick(t)
	task = h.store.status(a.ID)
	if task.Status != domain.BacklogFailed || !strings.Contains(task.ErrorMessage, "database is locked") {
		t.Fatalf("after attempt 3 = %+v, want failed with the error", task)
	}
	claims := map[string]bool{}
	for _, cfg := range h.spawner.spawned {
		claims[cfg.ClientRequestID] = true
	}
	if len(claims) != 3 {
		t.Fatalf("client request ids = %v, want a fresh one per attempt", claims)
	}
}

func TestBackoffHoldsProjectAndUsesFailureTime(t *testing.T) {
	h := newHarness(t, project("a", 3, 3), project("b", 1, 1))
	head := h.add(t, "a", "head", domain.BacklogNormal)
	next := h.add(t, "a", "next", domain.BacklogNormal)
	h.spawner.fail = func(ports.SpawnConfig) error {
		h.now = t0.Add(3 * time.Minute)
		return apierr.Conflict("WORKSPACE_PROVISION_FAILED", "setup failed", nil)
	}
	h.tick(t)
	task := h.store.status(head.ID)
	if task.NotBefore == nil || !task.NotBefore.Equal(t0.Add(4*time.Minute)) {
		t.Fatalf("retry time = %v, want a minute after failure", task.NotBefore)
	}
	h.spawner.fail = nil
	b := h.add(t, "b", "other project", domain.BacklogLow)
	h.tick(t)
	if h.store.status(next.ID).ClaimCount != 0 || h.store.status(b.ID).Status != domain.BacklogRunning {
		t.Fatalf("starts = %v, want only the other project to start during backoff", h.spawner.prompts())
	}
	h.now = *task.NotBefore
	h.tick(t)
	if got := h.spawner.prompts(); !slices.Equal(got, []string{"head", "other project", "head", "next"}) {
		t.Fatalf("starts = %v, want the retry before the next task", got)
	}
}

func TestPreLaunchStageFailuresAreRetryable(t *testing.T) {
	for _, code := range []string{
		"SPAWN_CREATE_FAILED", "SPAWN_PROMPT_FAILED", "SPAWN_SYSTEM_PROMPT_FAILED",
		"WORKSPACE_CREATE_FAILED", "WORKSPACE_PROVISION_FAILED", "SPAWN_BROWSER_CAPABILITY_FAILED",
		"SPAWN_PREPARE_FAILED", "SPAWN_PROMPT_DELIVERY_FAILED", "SPAWN_LAUNCH_COMMAND_FAILED",
		"SPAWN_SUPERVISOR_FAILED", "SPAWN_PREPARE_LAUNCH_FAILED",
	} {
		t.Run(code, func(t *testing.T) {
			h := newHarness(t, project("p", 1, 1))
			h.spawner.fail = func(ports.SpawnConfig) error { return apierr.Internal(code, "stage failed") }
			task := h.add(t, "p", "task", domain.BacklogNormal)
			h.tick(t)
			got := h.store.status(task.ID)
			if got.Status != domain.BacklogQueued || got.AttemptCount != 1 || got.DispatchedAt != nil || got.NotBefore == nil {
				t.Fatalf("task after %s = %+v, want requeued with backoff", code, got)
			}
		})
	}
}

// A runtime failure may come after the prompt was delivered (a TUI
// gets it when its pane is created, and the manager's rollback deletes the
// seed row), so it is never retried, even when no session row survives.
func TestStartedLaunchFailureIsNotRetried(t *testing.T) {
	h := newHarness(t, project("p", 3, 3))
	h.spawner.fail = func(ports.SpawnConfig) error {
		return apierr.Internal("RUNTIME_CREATE_FAILED", "tmux: set pane option failed")
	}
	a := h.add(t, "p", "a", domain.BacklogNormal)
	for i := 0; i < 3; i++ {
		h.tick(t)
		h.now = h.now.Add(10 * time.Minute)
	}
	task := h.store.status(a.ID)
	if task.Status != domain.BacklogFailed || !strings.Contains(task.ErrorMessage, "not retried") || !strings.Contains(task.ErrorMessage, "set pane option failed") {
		t.Fatalf("task = %+v, want failed, not retried, with the cause", task)
	}
	if len(h.spawner.spawned) != 1 {
		t.Fatalf("spawned %d times, want exactly one launch", len(h.spawner.spawned))
	}
}

func TestPermanentErrorFails(t *testing.T) {
	h := newHarness(t, project("p", 3, 3))
	h.spawner.fail = func(ports.SpawnConfig) error { return apierr.Invalid("BAD_MODEL", "unknown model", nil) }
	a := h.add(t, "p", "a", domain.BacklogNormal)
	h.tick(t)
	if task := h.store.status(a.ID); task.Status != domain.BacklogFailed {
		t.Fatalf("task = %+v, want failed on an invalid launch", task)
	}
}

// A launch that created its session row may already have delivered the
// prompt, even when it reports an error before committing. Retrying could do
// the task twice, so a live row is adopted and never killed or relaunched.
func TestUncommittedLiveLaunchIsAdoptedNotRetried(t *testing.T) {
	h := newHarness(t, project("p", 3, 3))
	h.spawner.fail = func(ports.SpawnConfig) error { return errors.New("commit write failed") }
	h.spawner.leaveSession = true
	a := h.add(t, "p", "a", domain.BacklogNormal)
	for i := 0; i < 3; i++ {
		h.tick(t)
		h.now = h.now.Add(10 * time.Minute)
	}
	task := h.store.status(a.ID)
	if task.Status != domain.BacklogRunning || task.SessionID == nil {
		t.Fatalf("task = %+v, want running on the adopted session", task)
	}
	if len(h.spawner.spawned) != 1 {
		t.Fatalf("spawned %d, want one launch", len(h.spawner.spawned))
	}
	if sess, _, _ := h.store.GetSession(context.Background(), *task.SessionID); sess.IsTerminated {
		t.Fatal("the adopted session was ended")
	}
}

func TestUncommittedEndedLaunchFailsWithoutRetry(t *testing.T) {
	h := newHarness(t, project("p", 3, 3))
	h.spawner.fail = func(ports.SpawnConfig) error { return errors.New("launch broke") }
	h.spawner.leaveSession, h.spawner.endLeftSession = true, true
	a := h.add(t, "p", "a", domain.BacklogNormal)
	for i := 0; i < 3; i++ {
		h.tick(t)
		h.now = h.now.Add(10 * time.Minute)
	}
	task := h.store.status(a.ID)
	if task.Status != domain.BacklogFailed || !strings.Contains(task.ErrorMessage, "not retried") {
		t.Fatalf("task = %+v, want failed and not retried", task)
	}
	if len(h.spawner.spawned) != 1 {
		t.Fatalf("spawned %d times, want exactly one launch", len(h.spawner.spawned))
	}
}

func TestRunningTaskFinishesWhenSessionEnds(t *testing.T) {
	h := newHarness(t, project("p", 3, 3))
	a := h.add(t, "p", "a", domain.BacklogNormal)
	h.tick(t)
	h.store.endSession(*h.store.status(a.ID).SessionID)
	h.tick(t)
	if task := h.store.status(a.ID); task.Status != domain.BacklogFinished {
		t.Fatalf("task = %+v, want finished", task)
	}
}

func TestSessionEndedBeforeLaunchCommittedFails(t *testing.T) {
	h := newHarness(t, project("p", 3, 3))
	a := h.add(t, "p", "a", domain.BacklogNormal)
	h.tick(t)
	sid := *h.store.status(a.ID).SessionID
	h.store.mu.Lock()
	h.store.sessions[sid].ClientRequestCommitted = false
	h.store.sessions[sid].IsTerminated = true
	h.store.mu.Unlock()
	h.tick(t)
	if task := h.store.status(a.ID); task.Status != domain.BacklogFailed {
		t.Fatalf("task = %+v, want failed when the launch never completed", task)
	}
}

func TestRunningTaskFailsWhenSessionMissing(t *testing.T) {
	h := newHarness(t, project("p", 3, 3))
	a := h.add(t, "p", "a", domain.BacklogNormal)
	h.tick(t)
	h.store.mu.Lock()
	delete(h.store.sessions, *h.store.tasks[a.ID].SessionID)
	h.store.mu.Unlock()
	h.tick(t)
	if task := h.store.status(a.ID); task.Status != domain.BacklogFailed || task.ErrorMessage == "" {
		t.Fatalf("task = %+v, want failed with a reason", task)
	}
}

// claimOnly simulates a daemon that died after claiming a task.
func claimOnly(t *testing.T, h *harness, id domain.BacklogTaskID) domain.BacklogTask {
	t.Helper()
	task, ok, err := h.store.ClaimBacklogQueueHead(context.Background(), "p", h.now, h.now.Add(spawnLease), "")
	if err != nil || !ok || task.ID != id {
		t.Fatalf("claim: %v %v %v", task.ID, ok, err)
	}
	return task
}

// After a crash, a claim with no session row is ambiguous too: startup
// reconciliation deletes uncommitted seed rows, including one whose prompt was
// delivered. It fails rather than retrying.
func TestReconcileFailsExpiredDispatchedClaimWithoutSession(t *testing.T) {
	h := newHarness(t, project("p", 3, 3))
	a := h.add(t, "p", "a", domain.BacklogNormal)
	claimed := claimOnly(t, h, a.ID)
	if ok, err := h.store.MarkBacklogTaskDispatched(context.Background(), a.ID, claimed.ClaimCount, h.now); err != nil || !ok {
		t.Fatalf("mark dispatched: %v %v", ok, err)
	}
	if err := h.svc.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if st := h.store.status(a.ID).Status; st != domain.BacklogStarting {
		t.Fatalf("status inside the lease = %s, want starting", st)
	}
	h.now = h.now.Add(spawnLease)
	if err := h.svc.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if task := h.store.status(a.ID); task.Status != domain.BacklogFailed || !strings.Contains(task.ErrorMessage, "not retried") {
		t.Fatalf("task = %+v, want failed and not retried", task)
	}
	h.tick(t)
	if len(h.spawner.spawned) != 0 {
		t.Fatalf("relaunched %d times, want none", len(h.spawner.spawned))
	}
}

func TestReconcileRequeuesClaimBeforeDispatch(t *testing.T) {
	h := newHarness(t, project("p", 3, 3))
	a := h.add(t, "p", "a", domain.BacklogNormal)
	claimOnly(t, h, a.ID)
	if err := h.svc.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if task := h.store.status(a.ID); task.Status != domain.BacklogQueued || task.AttemptCount != 0 {
		t.Fatalf("task = %+v, want queued without counting a failure", task)
	}
	h.tick(t)
	if task := h.store.status(a.ID); task.Status != domain.BacklogRunning || task.ClaimCount != 2 {
		t.Fatalf("task = %+v, want running under a fresh claim", task)
	}
}

func TestReconcileAdoptsCompletedLaunch(t *testing.T) {
	h := newHarness(t, project("p", 3, 3))
	a := h.add(t, "p", "a", domain.BacklogNormal)
	claimed := claimOnly(t, h, a.ID)
	sid := h.store.addSession(ports.SpawnConfig{ProjectID: "p", Kind: domain.KindWorker, ClientRequestID: requestID(claimed)}, true)
	if err := h.svc.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	task := h.store.status(a.ID)
	if task.Status != domain.BacklogRunning || task.SessionID == nil || *task.SessionID != sid {
		t.Fatalf("task = %+v, want running on the adopted session %s", task, sid)
	}
}

// After a crash between delivering the prompt and committing the launch, the
// row is uncommitted but the worker may be running the task: adopt it.
func TestReconcileAdoptsLiveUncommittedLaunch(t *testing.T) {
	h := newHarness(t, project("p", 3, 3))
	a := h.add(t, "p", "a", domain.BacklogNormal)
	claimed := claimOnly(t, h, a.ID)
	sid := h.store.addSession(ports.SpawnConfig{ProjectID: "p", Kind: domain.KindWorker, ClientRequestID: requestID(claimed)}, false)
	h.now = h.now.Add(spawnLease)
	if err := h.svc.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	task := h.store.status(a.ID)
	if task.Status != domain.BacklogRunning || task.SessionID == nil || *task.SessionID != sid {
		t.Fatalf("task = %+v, want running on %s", task, sid)
	}
	if sess, _, _ := h.store.GetSession(context.Background(), sid); sess.IsTerminated {
		t.Fatal("the adopted session was ended")
	}
	h.store.endSession(sid)
	h.tick(t)
	if task := h.store.status(a.ID); task.Status != domain.BacklogFailed || len(h.spawner.spawned) != 0 {
		t.Fatalf("after it ended uncommitted: %+v, %d spawns; want failed, never relaunched", task, len(h.spawner.spawned))
	}
}

func TestReconcileFailsEndedUncommittedLaunchWithoutRetry(t *testing.T) {
	h := newHarness(t, project("p", 3, 3))
	a := h.add(t, "p", "a", domain.BacklogNormal)
	claimed := claimOnly(t, h, a.ID)
	sid := h.store.addSession(ports.SpawnConfig{ProjectID: "p", Kind: domain.KindWorker, ClientRequestID: requestID(claimed)}, false)
	h.store.endSession(sid)
	h.tick(t)
	if task := h.store.status(a.ID); task.Status != domain.BacklogFailed || !strings.Contains(task.ErrorMessage, "not retried") {
		t.Fatalf("task = %+v, want failed and not retried", task)
	}
	if len(h.spawner.spawned) != 0 {
		t.Fatalf("relaunched %d times, want none", len(h.spawner.spawned))
	}
}

func TestQueuedTaskExpires(t *testing.T) {
	h := newHarness(t, project("p", 0, 0))
	a := h.add(t, "p", "a", domain.BacklogNormal)
	if a.ExpiresAt == nil || !a.ExpiresAt.Equal(t0.Add(domain.DefaultBacklogExpiry)) {
		t.Fatalf("expiresAt = %v, want 7 days after enqueue", a.ExpiresAt)
	}
	h.now = t0.Add(domain.DefaultBacklogExpiry)
	// Fill the project so the task cannot start before it expires.
	h.store.projects["p"] = project("p", 1, 1)
	h.store.mu.Lock()
	h.store.tasks["blocker"] = &domain.BacklogTask{ID: "blocker", ProjectID: "p", Status: domain.BacklogStarting}
	h.store.mu.Unlock()
	h.tick(t)
	if st := h.store.status(a.ID).Status; st != domain.BacklogExpired {
		t.Fatalf("status = %s, want expired", st)
	}
}

func TestInvalidBacklogLimitsSkipsProject(t *testing.T) {
	h := newHarness(t, project("bad", 101, 1), project("ok", 1, 1))
	h.add(t, "bad", "bad-1", domain.BacklogUrgent)
	h.add(t, "ok", "ok-1", domain.BacklogLow)
	h.tick(t)
	if got := h.spawner.prompts(); !slices.Equal(got, []string{"ok-1"}) {
		t.Fatalf("starts = %v, want only the valid project", got)
	}
}

func TestEnqueueValidatesInput(t *testing.T) {
	h := newHarness(t, project("p", 1, 1))
	ctx := context.Background()
	cases := []EnqueueInput{
		{ProjectID: "missing", Prompt: "x", CreatedBy: "human"},
		{ProjectID: "p", Prompt: "   ", CreatedBy: "human"},
		{ProjectID: "p", Prompt: "x", Name: strings.Repeat("n", 101), CreatedBy: "human"},
		{ProjectID: "p", Prompt: "x", Priority: 9, CreatedBy: "human"},
		{ProjectID: "p", Prompt: "x", ExpiresIn: -time.Hour, CreatedBy: "human"},
	}
	for i, in := range cases {
		if _, _, err := h.svc.Enqueue(ctx, in); err == nil {
			t.Fatalf("case %d (%+v) was accepted", i, in)
		}
	}
	task, pos, err := h.svc.Enqueue(ctx, EnqueueInput{ProjectID: "p", Prompt: "x", ExpiresIn: time.Hour, CreatedBy: "human"})
	if err != nil || pos != 1 || !task.ExpiresAt.Equal(t0.Add(time.Hour)) || !strings.HasPrefix(string(task.ID), "task-") {
		t.Fatalf("enqueue = %+v pos %d, %v", task, pos, err)
	}
	h.store.sessions["caller-1"] = &domain.SessionRecord{ID: "caller-1"}
	called, _, err := h.svc.Enqueue(ctx, EnqueueInput{ProjectID: "p", Prompt: "called", CreatedBy: "caller-1"})
	if err != nil || called.CreatedBy != "caller-1" {
		t.Fatalf("known caller task = %+v, %v", called, err)
	}
	if _, _, err := h.svc.Enqueue(ctx, EnqueueInput{ProjectID: "p", Prompt: "work", CreatedBy: "missing-caller"}); err == nil {
		t.Fatal("enqueue accepted a missing caller")
	}
}

func TestBacklogLaunchRequiresItsRecordedCreator(t *testing.T) {
	h := newHarness(t, project("p", 1, 1))
	h.store.sessions["creator"] = &domain.SessionRecord{ID: "creator", ProjectID: "p"}
	task, _, err := h.svc.Enqueue(t.Context(), EnqueueInput{
		ProjectID: "p", Prompt: "work", Priority: domain.BacklogNormal, CreatedBy: "creator",
	})
	if err != nil {
		t.Fatal(err)
	}
	delete(h.store.sessions, "creator")
	h.spawner.fail = func(cfg ports.SpawnConfig) error {
		if cfg.ParentSessionID != "creator" || !cfg.RequireParentSession {
			t.Errorf("launch omitted required creator: %+v", cfg)
		}
		return apierr.NotFound("SPAWN_PARENT_MISSING", "The session that queued this worker no longer exists.")
	}
	h.tick(t)
	if got := h.store.status(task.ID); got.Status != domain.BacklogFailed || got.SessionID != nil {
		t.Fatalf("task = %+v, want failed without a session", got)
	}
}

func TestRemoveAndBump(t *testing.T) {
	h := newHarness(t, project("p", 1, 1))
	ctx := context.Background()
	a := h.add(t, "p", "a", domain.BacklogNormal)
	b := h.add(t, "p", "b", domain.BacklogNormal)
	bumped, pos, err := h.svc.Bump(ctx, b.ID, nil)
	if err != nil || pos != 1 || bumped.Priority != domain.BacklogNormal {
		t.Fatalf("bump = %+v pos %d, %v", bumped, pos, err)
	}
	if err := h.svc.Remove(ctx, a.ID); err != nil {
		t.Fatalf("remove queued: %v", err)
	}
	h.tick(t)
	var apiErr *apierr.Error
	if err := h.svc.Remove(ctx, b.ID); !errors.As(err, &apiErr) || apiErr.Code != "BACKLOG_TASK_NOT_QUEUED" {
		t.Fatalf("remove running = %v, want BACKLOG_TASK_NOT_QUEUED", err)
	}
	if err := h.svc.Remove(ctx, "task-missing"); !errors.As(err, &apiErr) || apiErr.Kind != apierr.KindNotFound {
		t.Fatalf("remove missing = %v, want not found", err)
	}
}

func TestNudgeIsNonBlocking(t *testing.T) {
	h := newHarness(t)
	for i := 0; i < 3; i++ {
		h.svc.Nudge()
	}
	select {
	case <-h.svc.Nudges():
	default:
		t.Fatal("no nudge delivered")
	}
	select {
	case <-h.svc.Nudges():
		t.Fatal("nudges were not coalesced")
	default:
	}
}
