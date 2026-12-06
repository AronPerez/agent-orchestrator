package store_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

var backlogNow = time.Date(2026, time.December, 2, 12, 0, 0, 0, time.UTC)

func enqueueBacklog(t *testing.T, s *sqlite.Store, project, id string, priority domain.BacklogPriority) domain.BacklogTask {
	t.Helper()
	task, err := s.EnqueueBacklogTask(context.Background(), domain.BacklogTask{
		ID: domain.BacklogTaskID(id), ProjectID: domain.ProjectID(project),
		Name: id, Prompt: "do " + id, Priority: priority,
		CreatedBy: "human", CreatedAt: backlogNow,
	})
	if err != nil {
		t.Fatalf("enqueue %s: %v", id, err)
	}
	return task
}

func queuedIDs(t *testing.T, s *sqlite.Store, now time.Time) []string {
	t.Helper()
	tasks, err := s.ListQueuedBacklogTasks(context.Background(), now, 100)
	if err != nil {
		t.Fatalf("list queued: %v", err)
	}
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, string(task.ID))
	}
	return ids
}

func TestBacklogEnqueueOrdersByBandThenSequence(t *testing.T) {
	s := newTestStore(t)
	seedProject(t, s, "p")
	enqueueBacklog(t, s, "p", "a", domain.BacklogNormal)
	b := enqueueBacklog(t, s, "p", "b", domain.BacklogNormal)
	enqueueBacklog(t, s, "p", "c", domain.BacklogUrgent)
	enqueueBacklog(t, s, "p", "d", domain.BacklogLow)

	if got, want := queuedIDs(t, s, backlogNow), []string{"c", "a", "b", "d"}; !slices.Equal(got, want) {
		t.Fatalf("queue order = %v, want %v", got, want)
	}
	if b.Status != domain.BacklogQueued || b.QueueSeq != 2 {
		t.Fatalf("enqueued task = %+v, want queued with seq 2", b)
	}
	pos, err := s.BacklogQueuePosition(context.Background(), b)
	if err != nil || pos != 3 {
		t.Fatalf("position of b = %d, %v; want 3", pos, err)
	}
}

func TestBacklogBumpMovesToFrontOfBand(t *testing.T) {
	s := newTestStore(t)
	seedProject(t, s, "p")
	ctx := context.Background()
	enqueueBacklog(t, s, "p", "a", domain.BacklogNormal)
	enqueueBacklog(t, s, "p", "b", domain.BacklogNormal)
	enqueueBacklog(t, s, "p", "c", domain.BacklogUrgent)
	enqueueBacklog(t, s, "p", "d", domain.BacklogLow)

	if _, ok, err := s.BumpBacklogTask(ctx, "b", domain.BacklogNormal, backlogNow); err != nil || !ok {
		t.Fatalf("bump b: %v %v", ok, err)
	}
	if got, want := queuedIDs(t, s, backlogNow), []string{"c", "b", "a", "d"}; !slices.Equal(got, want) {
		t.Fatalf("after bump b: %v, want %v", got, want)
	}
	moved, ok, err := s.BumpBacklogTask(ctx, "d", domain.BacklogHigh, backlogNow)
	if err != nil || !ok || moved.Priority != domain.BacklogHigh {
		t.Fatalf("bump d into high: %+v %v %v", moved, ok, err)
	}
	if got, want := queuedIDs(t, s, backlogNow), []string{"c", "d", "b", "a"}; !slices.Equal(got, want) {
		t.Fatalf("after bump d: %v, want %v", got, want)
	}
	if _, ok, err := s.BumpBacklogTask(ctx, "missing", domain.BacklogNormal, backlogNow); err != nil || ok {
		t.Fatalf("bump of a missing task = %v %v, want not found", ok, err)
	}
}

func TestBacklogClaimIsConditionalAndBlocksRemove(t *testing.T) {
	s := newTestStore(t)
	seedProject(t, s, "p")
	ctx := context.Background()
	enqueueBacklog(t, s, "p", "a", domain.BacklogNormal)
	lease := backlogNow.Add(2 * time.Minute)

	claimed, ok, err := s.ClaimBacklogTask(ctx, "a", backlogNow, lease)
	if err != nil || !ok || claimed.Status != domain.BacklogStarting || claimed.ClaimCount != 1 {
		t.Fatalf("first claim = %+v %v %v", claimed, ok, err)
	}
	if _, ok, err := s.ClaimBacklogTask(ctx, "a", backlogNow, lease); err != nil || ok {
		t.Fatalf("second claim = %v %v, want refused", ok, err)
	}
	if ok, err := s.RemoveBacklogTask(ctx, "a", backlogNow); err != nil || ok {
		t.Fatalf("remove of a starting task = %v %v, want refused", ok, err)
	}
	if _, ok, err := s.BumpBacklogTask(ctx, "a", domain.BacklogUrgent, backlogNow); err != nil || ok {
		t.Fatalf("bump of a starting task = %v %v, want refused", ok, err)
	}
	if ok, err := s.ReleaseBacklogTask(ctx, "a", "held", nil, false, backlogNow); err != nil || !ok {
		t.Fatalf("release: %v %v", ok, err)
	}
	if ok, err := s.RemoveBacklogTask(ctx, "a", backlogNow); err != nil || !ok {
		t.Fatalf("remove of a queued task = %v %v, want removed", ok, err)
	}
	got, _, err := s.GetBacklogTask(ctx, "a")
	if err != nil || got.Status != domain.BacklogRemoved || got.FinishedAt == nil {
		t.Fatalf("removed task = %+v, %v", got, err)
	}
	if _, ok, err := s.ClaimBacklogTask(ctx, "a", backlogNow, lease); err != nil || ok {
		t.Fatalf("claim of a removed task = %v %v, want refused", ok, err)
	}
}

func TestBacklogReleaseBackoffAndAttempts(t *testing.T) {
	s := newTestStore(t)
	seedProject(t, s, "p")
	ctx := context.Background()
	enqueueBacklog(t, s, "p", "a", domain.BacklogNormal)
	lease := backlogNow.Add(2 * time.Minute)

	if _, _, err := s.ClaimBacklogTask(ctx, "a", backlogNow, lease); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReleaseBacklogTask(ctx, "a", "no room", nil, false, backlogNow); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.ClaimBacklogTask(ctx, "a", backlogNow, lease); err != nil {
		t.Fatal(err)
	}
	retryAt := backlogNow.Add(time.Minute)
	if _, err := s.ReleaseBacklogTask(ctx, "a", "spawn failed", &retryAt, true, backlogNow); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.GetBacklogTask(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if got.ClaimCount != 2 || got.AttemptCount != 1 || got.ErrorMessage != "spawn failed" || got.Status != domain.BacklogQueued {
		t.Fatalf("after release = %+v, want 2 claims, 1 attempt, queued", got)
	}
	if ids := queuedIDs(t, s, backlogNow); len(ids) != 0 {
		t.Fatalf("queued before not_before = %v, want none", ids)
	}
	if ids := queuedIDs(t, s, retryAt); !slices.Equal(ids, []string{"a"}) {
		t.Fatalf("queued at not_before = %v, want [a]", ids)
	}
}

func TestBacklogLifecycleRunningFinishedFailed(t *testing.T) {
	s := newTestStore(t)
	seedProject(t, s, "p")
	ctx := context.Background()
	enqueueBacklog(t, s, "p", "a", domain.BacklogNormal)
	enqueueBacklog(t, s, "p", "b", domain.BacklogNormal)
	sess, err := s.CreateSession(ctx, sampleRecord("p"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []domain.BacklogTaskID{"a", "b"} {
		if _, _, err := s.ClaimBacklogTask(ctx, id, backlogNow, backlogNow.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := s.MarkBacklogTaskRunning(ctx, "a", sess.ID, backlogNow); err != nil || !ok {
		t.Fatalf("mark running: %v %v", ok, err)
	}
	active, err := s.ListActiveBacklogTasks(ctx)
	if err != nil || len(active) != 2 {
		t.Fatalf("active tasks = %d, %v; want 2", len(active), err)
	}
	if ok, err := s.FinishBacklogTask(ctx, "a", backlogNow); err != nil || !ok {
		t.Fatalf("finish: %v %v", ok, err)
	}
	if ok, err := s.FailBacklogTask(ctx, "b", "bad model", backlogNow); err != nil || !ok {
		t.Fatalf("fail: %v %v", ok, err)
	}
	a, _, _ := s.GetBacklogTask(ctx, "a")
	b, _, _ := s.GetBacklogTask(ctx, "b")
	if a.Status != domain.BacklogFinished || a.SessionID == nil || *a.SessionID != sess.ID || a.StartedAt == nil {
		t.Fatalf("finished task = %+v", a)
	}
	if b.Status != domain.BacklogFailed || b.ErrorMessage != "bad model" {
		t.Fatalf("failed task = %+v", b)
	}
	enqueueBacklog(t, s, "p", "c", domain.BacklogNormal)
	live, err := s.ListBacklogTasks(ctx, domain.BacklogFilter{})
	if err != nil || len(live) != 1 || live[0].ID != "c" {
		t.Fatalf("list live = %+v, %v; want only c", live, err)
	}
	project := domain.ProjectID("p")
	all, err := s.ListBacklogTasks(ctx, domain.BacklogFilter{ProjectID: &project, IncludeHistory: true})
	if err != nil || len(all) != 3 || all[0].ID != "c" {
		t.Fatalf("list all = %+v, %v; want c then history", all, err)
	}
	finished := domain.BacklogFinished
	filtered, err := s.ListBacklogTasks(ctx, domain.BacklogFilter{ProjectID: &project, Status: &finished, IncludeHistory: true})
	if err != nil || len(filtered) != 1 || filtered[0].ID != "a" {
		t.Fatalf("list finished = %+v, %v; want only a", filtered, err)
	}
}

func TestBacklogExpireOnlyQueued(t *testing.T) {
	s := newTestStore(t)
	seedProject(t, s, "p")
	ctx := context.Background()
	past := backlogNow.Add(-time.Hour)
	for _, id := range []string{"old", "running"} {
		if _, err := s.EnqueueBacklogTask(ctx, domain.BacklogTask{
			ID: domain.BacklogTaskID(id), ProjectID: "p", Name: id, Prompt: id,
			Priority: domain.BacklogNormal, ExpiresAt: &past, CreatedBy: "human", CreatedAt: past,
		}); err != nil {
			t.Fatal(err)
		}
	}
	enqueueBacklog(t, s, "p", "fresh", domain.BacklogNormal)
	if _, _, err := s.ClaimBacklogTask(ctx, "running", backlogNow, backlogNow.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	n, err := s.ExpireBacklogTasks(ctx, backlogNow)
	if err != nil || n != 1 {
		t.Fatalf("expired = %d, %v; want 1", n, err)
	}
	old, _, _ := s.GetBacklogTask(ctx, "old")
	running, _, _ := s.GetBacklogTask(ctx, "running")
	if old.Status != domain.BacklogExpired || running.Status != domain.BacklogStarting {
		t.Fatalf("old = %s, running = %s", old.Status, running.Status)
	}
	if ids := queuedIDs(t, s, backlogNow); !slices.Equal(ids, []string{"fresh"}) {
		t.Fatalf("queued = %v, want [fresh]", ids)
	}
}

// TestCountActiveBacklogSessions pins which backlog sessions fill a slot: live,
// awake, local and mid-task, or launched inside the grace window. Idle (for
// example waiting on PR review), hibernated, moved and ended sessions do not,
// and sessions the backlog did not start never count.
func TestCountActiveBacklogSessions(t *testing.T) {
	s := newTestStore(t)
	seedProject(t, s, "p")
	seedProject(t, s, "other")
	ctx := context.Background()
	launchedAt := backlogNow.Add(-10 * time.Minute)
	graceAfter := backlogNow.Add(-2 * time.Minute)

	run := func(id string, mutate func(domain.SessionRecord)) {
		t.Helper()
		enqueueBacklog(t, s, "p", id, domain.BacklogNormal)
		if _, _, err := s.ClaimBacklogTask(ctx, domain.BacklogTaskID(id), launchedAt, launchedAt.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		rec := sampleRecord("p")
		rec.Activity = domain.Activity{State: domain.ActivityActive, LastActivityAt: launchedAt}
		sess, err := s.CreateSession(ctx, rec)
		if err != nil {
			t.Fatal(err)
		}
		if mutate != nil {
			mutate(sess)
		}
		if _, err := s.MarkBacklogTaskRunning(ctx, domain.BacklogTaskID(id), sess.ID, launchedAt); err != nil {
			t.Fatal(err)
		}
	}
	count := func() int {
		t.Helper()
		n, err := s.CountActiveBacklogSessions(ctx, "p", graceAfter)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	run("active", nil)
	update := func(change func(*domain.SessionRecord)) func(domain.SessionRecord) {
		return func(r domain.SessionRecord) {
			change(&r)
			if err := s.UpdateSession(ctx, r); err != nil {
				t.Fatal(err)
			}
		}
	}
	run("waiting", update(func(r *domain.SessionRecord) { r.Activity.State = domain.ActivityWaitingInput }))
	run("blocked", update(func(r *domain.SessionRecord) { r.Activity.State = domain.ActivityBlocked }))
	if got := count(); got != 3 {
		t.Fatalf("mid-task sessions counted = %d, want 3", got)
	}
	run("idle", update(func(r *domain.SessionRecord) { r.Activity.State = domain.ActivityIdle }))
	run("hibernated", func(r domain.SessionRecord) {
		current, _, err := s.GetSession(ctx, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		at := launchedAt
		if ok, err := s.SetSessionHibernated(ctx, r.ID, current.Revision, &at); err != nil || !ok {
			t.Fatalf("hibernate: %v %v", ok, err)
		}
	})
	// A moved session is also terminated, so "ended" covers it.
	run("ended", update(func(r *domain.SessionRecord) { r.IsTerminated = true }))
	if got := count(); got != 3 {
		t.Fatalf("after idle/hibernated/ended = %d, want 3", got)
	}

	// A manual session that is active does not fill a backlog slot.
	manual := sampleRecord("p")
	manual.Activity = domain.Activity{State: domain.ActivityActive, LastActivityAt: launchedAt}
	if _, err := s.CreateSession(ctx, manual); err != nil {
		t.Fatal(err)
	}
	// A claimed launch holds its slot before any session exists.
	enqueueBacklog(t, s, "p", "claimed", domain.BacklogNormal)
	if _, _, err := s.ClaimBacklogTask(ctx, "claimed", backlogNow, backlogNow.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := count(); got != 4 {
		t.Fatalf("with a manual session and a claimed launch = %d, want 4", got)
	}

	// An idle session launched inside the grace window still holds its slot.
	enqueueBacklog(t, s, "p", "fresh", domain.BacklogNormal)
	if _, _, err := s.ClaimBacklogTask(ctx, "fresh", backlogNow, backlogNow.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	fresh := sampleRecord("p")
	fresh.Activity = domain.Activity{State: domain.ActivityIdle, LastActivityAt: backlogNow}
	freshSess, err := s.CreateSession(ctx, fresh)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.MarkBacklogTaskRunning(ctx, "fresh", freshSess.ID, backlogNow); err != nil {
		t.Fatal(err)
	}
	if got := count(); got != 5 {
		t.Fatalf("with an idle session in its launch grace = %d, want 5", got)
	}
	if n, err := s.CountActiveBacklogSessions(ctx, "other", graceAfter); err != nil || n != 0 {
		t.Fatalf("other project = %d, %v; want 0", n, err)
	}
}
