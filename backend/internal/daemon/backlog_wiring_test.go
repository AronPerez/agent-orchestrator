package daemon

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	backlogsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/backlog"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

// storeSpawner launches a backlog task by writing a real session row through
// the client-request path the session manager uses, committed as a finished
// launch, so the scheduler and the slot count run against real SQL.
type storeSpawner struct {
	store  *sqlite.Store
	clock  func() time.Time
	mu     sync.Mutex
	starts int
}

func (s *storeSpawner) Spawn(ctx context.Context, cfg ports.SpawnConfig) (domain.Session, int, int, error) {
	now := s.clock()
	rec, _, err := s.store.CreateClientRequestSession(ctx, domain.SessionRecord{
		ProjectID: cfg.ProjectID, Kind: cfg.Kind, Harness: domain.HarnessClaudeCode,
		Activity:        domain.Activity{State: domain.ActivityActive, LastActivityAt: now},
		ClientRequestID: cfg.ClientRequestID, ClientRequestHash: cfg.ClientRequestHash,
		CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		return domain.Session{}, 0, 0, err
	}
	if err := s.store.CommitClientRequestSession(ctx, rec.ID); err != nil {
		return domain.Session{}, 0, 0, err
	}
	s.mu.Lock()
	s.starts++
	s.mu.Unlock()
	return domain.Session{ID: rec.ID}, 0, 0, nil
}

func (s *storeSpawner) RequestKill(ctx context.Context, id domain.SessionID) (sessionmanager.KillResult, error) {
	rec, _, err := s.store.GetSession(ctx, id)
	if err != nil {
		return sessionmanager.KillResult{}, err
	}
	rec.IsTerminated = true
	return sessionmanager.KillResult{Freed: true}, s.store.UpdateSession(ctx, rec)
}

func (s *storeSpawner) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.starts
}

func seedBacklogProject(t *testing.T, store *sqlite.Store, id string, limit int) {
	t.Helper()
	if err := store.UpsertProject(context.Background(), domain.ProjectRecord{
		ID: id, Path: "/tmp/" + id, RegisteredAt: time.Now().UTC(),
		Config: domain.ProjectConfig{Backlog: domain.BacklogConfig{Limits: domain.AutomatedSessionLimits{MaxConcurrent: limit, MaxStartsPerPass: 2}}},
	}); err != nil {
		t.Fatal(err)
	}
}

// midTaskBacklogSessions counts running backlog tasks whose session is live
// and mid-task, independently of the store's slot query.
func midTaskBacklogSessions(t *testing.T, store *sqlite.Store) int {
	t.Helper()
	ctx := context.Background()
	tasks, err := store.ListActiveBacklogTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, task := range tasks {
		if task.SessionID == nil {
			continue
		}
		rec, ok, err := store.GetSession(ctx, *task.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		if ok && !rec.IsTerminated && rec.Activity.State == domain.ActivityActive {
			n++
		}
	}
	return n
}

// TestBacklogLimitUnderLoad drives a project's backlog limit to its ceiling
// against the real store. Twenty tasks, limit 3: after every tick no more
// than 3 backlog sessions are mid-task, the limit is reached, at least one
// tick holds a task back because the project is full, and every task ends.
func TestBacklogLimitUnderLoad(t *testing.T) {
	const limit, total = 3, 20
	store := sqlitetest.MustOpen(t)
	seedBacklogProject(t, store, "p", limit)
	ctx := context.Background()
	now := time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	spawner := &storeSpawner{store: store, clock: clock}
	svc := backlogsvc.New(backlogsvc.Deps{Store: store, Spawner: spawner, Clock: clock})

	bands := []domain.BacklogPriority{domain.BacklogNormal, domain.BacklogUrgent, domain.BacklogLow, domain.BacklogHigh}
	for i := 0; i < total; i++ {
		if _, _, err := svc.Enqueue(ctx, backlogsvc.EnqueueInput{
			ProjectID: "p", Prompt: fmt.Sprintf("task %02d", i), Priority: bands[i%len(bands)], CreatedBy: "human",
		}); err != nil {
			t.Fatal(err)
		}
	}

	rng := rand.New(rand.NewSource(7))
	maxSeen, held := 0, false
	for step := 0; step < 400; step++ {
		if err := svc.Tick(ctx, now); err != nil {
			t.Fatalf("tick %d: %v", step, err)
		}
		active := midTaskBacklogSessions(t, store)
		if active > limit {
			t.Fatalf("tick %d: %d backlog sessions mid-task, limit %d", step, active, limit)
		}
		maxSeen = max(maxSeen, active)
		queued, err := store.ListQueuedBacklogTasks(ctx, now, 100)
		if err != nil {
			t.Fatal(err)
		}
		used, _, err := svc.Slots(ctx, "p")
		if err != nil {
			t.Fatal(err)
		}
		if len(queued) > 0 && used >= limit {
			held = true
		}

		// Each live session keeps working, finishes its turn (idle), or ends.
		tasks, err := store.ListActiveBacklogTasks(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, task := range tasks {
			if task.SessionID == nil {
				continue
			}
			rec, _, err := store.GetSession(ctx, *task.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			if rec.IsTerminated {
				continue
			}
			switch rng.Intn(4) {
			case 0:
				rec.Activity.State = domain.ActivityIdle
			case 1:
				rec.IsTerminated = true
			default:
				continue
			}
			if err := store.UpdateSession(ctx, rec); err != nil {
				t.Fatal(err)
			}
		}
		now = now.Add(time.Duration(30+rng.Intn(150)) * time.Second)

		all, err := store.ListBacklogTasks(ctx, domain.BacklogFilter{IncludeHistory: true})
		if err != nil {
			t.Fatal(err)
		}
		done := 0
		for _, task := range all {
			if task.Status == domain.BacklogFinished {
				done++
			}
		}
		if done == total {
			break
		}
	}

	if maxSeen != limit {
		t.Fatalf("the most backlog sessions mid-task at once = %d, want the limit %d to be reached", maxSeen, limit)
	}
	if !held {
		t.Fatal("no tick held a task back because the project was full: the limit was never exercised")
	}
	all, err := store.ListBacklogTasks(ctx, domain.BacklogFilter{IncludeHistory: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range all {
		if task.Status != domain.BacklogFinished {
			t.Fatalf("task %s ended %s, want every task finished", task.ID, task.Status)
		}
	}
	if spawner.count() != total {
		t.Fatalf("started %d sessions, want exactly %d (one per task)", spawner.count(), total)
	}
}

// TestStartBacklogStartsQueuedTaskOnNudge checks the daemon loop: enqueueing
// nudges the scheduler, so a task starts without waiting for the 15 s tick.
func TestStartBacklogStartsQueuedTaskOnNudge(t *testing.T) {
	store := sqlitetest.MustOpen(t)
	seedBacklogProject(t, store, "p", 1)
	ctx, cancel := context.WithCancel(context.Background())
	spawner := &storeSpawner{store: store, clock: time.Now}
	svc, done := startBacklog(ctx, store, spawner, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer func() {
		cancel()
		<-done
	}()
	if _, _, err := svc.Enqueue(ctx, backlogsvc.EnqueueInput{ProjectID: "p", Prompt: "now", CreatedBy: "human"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for spawner.count() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the queued task did not start within 5s of being enqueued")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
