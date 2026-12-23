package backlog

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

func retryable() EnqueueInput {
	return EnqueueInput{
		ProjectID: "p", Name: "worker", Prompt: "fix it", IssueID: "github:acme/shop#7", Harness: domain.HarnessCodex,
		Model: "m1", Effort: "high", Priority: domain.BacklogNormal, CreatedBy: "human", ClientRequestID: "r1",
		StartIfAvailable: true,
	}
}

func (h *harness) enqueue(t *testing.T, in EnqueueInput) domain.BacklogTask {
	t.Helper()
	task, _, err := h.svc.Enqueue(t.Context(), in)
	if err != nil {
		t.Fatalf("enqueue: %v", err)
	}
	h.svc.WaitForLaunches()
	return task
}

func (h *harness) stored(t *testing.T) []domain.BacklogTask {
	t.Helper()
	tasks, err := h.svc.List(t.Context(), domain.BacklogFilter{IncludeHistory: true})
	if err != nil {
		t.Fatal(err)
	}
	return tasks
}

func TestEnqueueWithARequestIDQueuesAndStartsOnce(t *testing.T) {
	h := newHarness(t, project("p", 3, 3))
	first := h.enqueue(t, retryable())
	again := h.enqueue(t, retryable())
	if again.ID != first.ID || again.SessionID == nil || *again.SessionID != *first.SessionID {
		t.Fatalf("retry returned %+v, want the first task %+v", again, first)
	}
	h.tick(t)
	if tasks, starts := h.stored(t), len(h.spawner.spawned); len(tasks) != 1 || starts != 1 {
		t.Fatalf("tasks=%d starts=%d, want one of each", len(tasks), starts)
	}
}

// bothMiss holds back the first two lookups until both have found nothing, as
// when the same request arrives twice at the same moment.
type bothMiss struct {
	*fakeStore
	mu    sync.Mutex
	looks int
	both  chan struct{}
}

func (b *bothMiss) GetBacklogTask(ctx context.Context, id domain.BacklogTaskID) (domain.BacklogTask, bool, error) {
	task, ok, err := b.fakeStore.GetBacklogTask(ctx, id)
	b.mu.Lock()
	b.looks++
	look := b.looks
	b.mu.Unlock()
	if look == 2 {
		close(b.both)
	}
	if look <= 2 {
		select {
		case <-b.both:
		case <-time.After(5 * time.Second):
		}
	}
	return task, ok, err
}

func TestEnqueueWithARequestIDArrivingTwiceAtOnceQueuesOnce(t *testing.T) {
	store := &bothMiss{fakeStore: newFakeStore(project("p", 3, 3)), both: make(chan struct{})}
	svc := New(Deps{Store: store, Spawner: &fakeSpawner{store: store.fakeStore}, Clock: func() time.Time { return t0 }})
	var wait sync.WaitGroup
	ids := make([]domain.BacklogTaskID, 2)
	for i := range ids {
		wait.Go(func() {
			task, _, err := svc.Enqueue(t.Context(), retryable())
			if err != nil {
				t.Errorf("enqueue: %v", err)
			}
			ids[i] = task.ID
		})
	}
	wait.Wait()
	svc.WaitForLaunches()
	spawner := svc.spawner.(*fakeSpawner)
	if ids[0] == "" || ids[0] != ids[1] || len(store.tasks) != 1 || len(spawner.spawned) != 1 {
		t.Fatalf("ids=%v tasks=%d starts=%d, want one task started once", ids, len(store.tasks), len(spawner.spawned))
	}
}

func TestEnqueueRefusesARequestIDUsedForOtherWork(t *testing.T) {
	for field, change := range map[string]func(*EnqueueInput){
		"prompt": func(in *EnqueueInput) { in.Prompt = "other work" },
		"name":   func(in *EnqueueInput) { in.Name = "other" },
		"issue":  func(in *EnqueueInput) { in.IssueID = "github:acme/shop#8" },
		"agent":  func(in *EnqueueInput) { in.Harness = domain.HarnessClaudeCode },
		"model":  func(in *EnqueueInput) { in.Model = "m2" },
		"effort": func(in *EnqueueInput) { in.Effort = "low" },
	} {
		t.Run(field, func(t *testing.T) {
			h := newHarness(t, project("p", 3, 3))
			h.enqueue(t, retryable())
			in := retryable()
			change(&in)
			_, _, err := h.svc.Enqueue(t.Context(), in)
			var apiErr *apierr.Error
			if !errors.As(err, &apiErr) || apiErr.Code != "BACKLOG_REQUEST_CONFLICT" || apiErr.Kind != apierr.KindConflict {
				t.Fatalf("other %s under the same id = %v, want BACKLOG_REQUEST_CONFLICT", field, err)
			}
			h.svc.WaitForLaunches()
			if tasks, starts := h.stored(t), len(h.spawner.spawned); len(tasks) != 1 || starts != 1 {
				t.Fatalf("tasks=%d starts=%d, want the first only", len(tasks), starts)
			}
		})
	}
}

func TestEnqueueReplaysAnEndedTaskWithoutStartingIt(t *testing.T) {
	for _, status := range []domain.BacklogTaskStatus{domain.BacklogFinished, domain.BacklogFailed, domain.BacklogExpired, domain.BacklogRemoved} {
		t.Run(string(status), func(t *testing.T) {
			h := newHarness(t, project("p", 3, 3))
			in := retryable()
			in.StartIfAvailable = false
			first := h.enqueue(t, in)
			h.store.tasks[first.ID].Status = status
			in.StartIfAvailable = true
			again := h.enqueue(t, in)
			if again.ID != first.ID || again.Status != status {
				t.Fatalf("retry = %+v, want the %s task %s", again, status, first.ID)
			}
			h.tick(t)
			if tasks, starts := h.stored(t), len(h.spawner.spawned); len(tasks) != 1 || starts != 0 {
				t.Fatalf("tasks=%d starts=%d, want nothing new and nothing started", len(tasks), starts)
			}
		})
	}
}

// Priority and expiry say when a task may start, not what it does. A queued
// task can be bumped, so a retry of the first command must still find it.
func TestEnqueueReplayKeepsTheStoredPriorityAndExpiry(t *testing.T) {
	h := newHarness(t, project("p", 3, 3))
	in := retryable()
	in.StartIfAvailable = false
	first := h.enqueue(t, in)
	if _, _, err := h.svc.Bump(t.Context(), first.ID, new(domain.BacklogUrgent)); err != nil {
		t.Fatal(err)
	}
	h.now = h.now.Add(time.Hour)
	in.Priority, in.ExpiresIn = domain.BacklogLow, time.Minute
	again, position, err := h.svc.Enqueue(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if again.ID != first.ID || again.Priority != domain.BacklogUrgent || !again.ExpiresAt.Equal(*first.ExpiresAt) || position != 1 {
		t.Fatalf("retry = %+v at %d, want the stored task as it is", again, position)
	}
}

func TestEnqueueKeepsRequestIDsPerProject(t *testing.T) {
	h := newHarness(t, project("p", 3, 3), project("q", 3, 3))
	in := retryable()
	inP := h.enqueue(t, in)
	in.ProjectID = "q"
	inQ := h.enqueue(t, in)
	if inP.ID == inQ.ID || len(h.stored(t)) != 2 {
		t.Fatalf("ids %s and %s, want a task in each project", inP.ID, inQ.ID)
	}
	in.ClientRequestID = ""
	h.enqueue(t, in)
	h.enqueue(t, in)
	if got := len(h.stored(t)); got != 4 {
		t.Fatalf("tasks = %d, want every start without an id queued again", got)
	}
}

// A short issue id is written in full before it is stored and before it is
// compared, so the same short id is the same work.
func TestEnqueueReplayComparesTheIssueWrittenInFull(t *testing.T) {
	record := project("p", 3, 3)
	record.RepoOriginURL = "git@github.com:acme/shop.git"
	h := newHarness(t, record)
	in := retryable()
	in.IssueID = "12"
	first := h.enqueue(t, in)
	if first.IssueID != "github:acme/shop#12" {
		t.Fatalf("stored issue = %q, want it in full", first.IssueID)
	}
	for _, issue := range []domain.IssueID{"12", "github:acme/shop#12"} {
		in.IssueID = issue
		if again := h.enqueue(t, in); again.ID != first.ID {
			t.Fatalf("issue %q gave task %s, want %s", issue, again.ID, first.ID)
		}
	}
}
