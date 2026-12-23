package store_test

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

var backlogNow = time.Date(2026, time.December, 2, 12, 0, 0, 0, time.UTC)

func TestBacklogProjectArchiveRemovesPendingTasks(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	seedProject(t, s, "removed")
	seedProject(t, s, "live")
	enqueueBacklog(t, s, "removed", "starting", domain.BacklogNormal)
	enqueueBacklog(t, s, "removed", "queued", domain.BacklogNormal)
	enqueueBacklog(t, s, "live", "unrelated", domain.BacklogNormal)
	lease := backlogNow.Add(time.Minute)
	if task, ok, err := s.ClaimBacklogQueueHead(ctx, "removed", backlogNow, lease, ""); err != nil || !ok || task.ID != "starting" {
		t.Fatalf("claim before archive = %s, %v, %v", task.ID, ok, err)
	}
	if ok, err := s.ArchiveProject(ctx, "removed", backlogNow); err != nil || !ok {
		t.Fatalf("archive = %v, %v", ok, err)
	}
	for _, id := range []domain.BacklogTaskID{"starting", "queued"} {
		task, ok, err := s.GetBacklogTask(ctx, id)
		if err != nil || !ok || task.Status != domain.BacklogRemoved || task.FinishedAt == nil {
			t.Fatalf("archived project's task %s = %+v, %v, %v; want removed", id, task, ok, err)
		}
	}
	if _, ok, err := s.ClaimBacklogQueueHead(ctx, "removed", backlogNow, lease, ""); err != nil || ok {
		t.Fatalf("claim after archive = %v, %v; want refused", ok, err)
	}
	if _, err := s.EnqueueBacklogTask(ctx, domain.BacklogTask{ID: "new", ProjectID: "removed"}); !errors.Is(err, domain.ErrBacklogProjectUnavailable) {
		t.Fatalf("enqueue after archive = %v, want project unavailable", err)
	}
	if got := queuedIDs(t, s); !slices.Equal(got, []string{"unrelated"}) {
		t.Fatalf("queue after archive = %v, want [unrelated]", got)
	}
}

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

func queuedIDs(t *testing.T, s *sqlite.Store) []string {
	t.Helper()
	tasks, err := s.ListBacklogTasks(context.Background(), domain.BacklogFilter{})
	if err != nil {
		t.Fatalf("list queued: %v", err)
	}
	ids := make([]string, 0, len(tasks))
	for _, task := range tasks {
		if task.Status == domain.BacklogQueued {
			ids = append(ids, string(task.ID))
		}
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

	if got, want := queuedIDs(t, s), []string{"c", "a", "b", "d"}; !slices.Equal(got, want) {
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
	if got, want := queuedIDs(t, s), []string{"c", "b", "a", "d"}; !slices.Equal(got, want) {
		t.Fatalf("after bump b: %v, want %v", got, want)
	}
	moved, ok, err := s.BumpBacklogTask(ctx, "d", domain.BacklogHigh, backlogNow)
	if err != nil || !ok || moved.Priority != domain.BacklogHigh {
		t.Fatalf("bump d into high: %+v %v %v", moved, ok, err)
	}
	if got, want := queuedIDs(t, s), []string{"c", "d", "b", "a"}; !slices.Equal(got, want) {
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

	if _, ok, err := s.ClaimBacklogQueueHead(ctx, "p", backlogNow, lease, "other"); err != nil || ok {
		t.Fatalf("nonmatching claim = %v %v, want refused", ok, err)
	}
	claimed, ok, err := s.ClaimBacklogQueueHead(ctx, "p", backlogNow, lease, "a")
	if err != nil || !ok || claimed.ID != "a" || claimed.Status != domain.BacklogStarting || claimed.ClaimCount != 1 {
		t.Fatalf("first claim = %+v %v %v", claimed, ok, err)
	}
	if _, ok, err := s.ClaimBacklogQueueHead(ctx, "p", backlogNow, lease, ""); err != nil || ok {
		t.Fatalf("second claim = %v %v, want refused", ok, err)
	}
	if ok, err := s.RemoveBacklogTask(ctx, "a", backlogNow); err != nil || ok {
		t.Fatalf("remove of a starting task = %v %v, want refused", ok, err)
	}
	if _, ok, err := s.BumpBacklogTask(ctx, "a", domain.BacklogUrgent, backlogNow); err != nil || ok {
		t.Fatalf("bump of a starting task = %v %v, want refused", ok, err)
	}
	if ok, err := s.MarkBacklogTaskDispatched(ctx, "a", claimed.ClaimCount+1, backlogNow); err != nil || ok {
		t.Fatalf("mark another claim dispatched = %v %v, want refused", ok, err)
	}
	if ok, err := s.MarkBacklogTaskDispatched(ctx, "a", claimed.ClaimCount, lease); err != nil || ok {
		t.Fatalf("mark expired claim dispatched = %v %v, want refused", ok, err)
	}
	if ok, err := s.MarkBacklogTaskDispatched(ctx, "a", claimed.ClaimCount, backlogNow); err != nil || !ok {
		t.Fatalf("mark current claim dispatched = %v %v, want success", ok, err)
	}
	if task, _, err := s.GetBacklogTask(ctx, "a"); err != nil || task.DispatchedAt == nil || !task.DispatchedAt.Equal(backlogNow) {
		t.Fatalf("stored dispatch time = %v, %v", task.DispatchedAt, err)
	}
	if ok, err := s.ReleaseBacklogTask(ctx, "a", "held", nil, false, backlogNow); err != nil || !ok {
		t.Fatalf("release: %v %v", ok, err)
	}
	if task, _, err := s.GetBacklogTask(ctx, "a"); err != nil || task.DispatchedAt != nil {
		t.Fatalf("release left dispatch time = %v, %v", task.DispatchedAt, err)
	}
	if ok, err := s.RemoveBacklogTask(ctx, "a", backlogNow); err != nil || !ok {
		t.Fatalf("remove of a queued task = %v %v, want removed", ok, err)
	}
	got, _, err := s.GetBacklogTask(ctx, "a")
	if err != nil || got.Status != domain.BacklogRemoved || got.FinishedAt == nil {
		t.Fatalf("removed task = %+v, %v", got, err)
	}
	if _, ok, err := s.ClaimBacklogQueueHead(ctx, "p", backlogNow, lease, ""); err != nil || ok {
		t.Fatalf("claim of a removed task = %v %v, want refused", ok, err)
	}
}

func TestBacklogReleaseBackoffAndAttempts(t *testing.T) {
	s := newTestStore(t)
	seedProject(t, s, "p")
	ctx := context.Background()
	enqueueBacklog(t, s, "p", "a", domain.BacklogNormal)
	enqueueBacklog(t, s, "p", "b", domain.BacklogNormal)
	lease := backlogNow.Add(2 * time.Minute)

	if task, ok, err := s.ClaimBacklogQueueHead(ctx, "p", backlogNow, lease, ""); err != nil || !ok || task.ID != "a" {
		t.Fatalf("first claim: %s %v %v", task.ID, ok, err)
	}
	if _, err := s.ReleaseBacklogTask(ctx, "a", "no room", nil, false, backlogNow); err != nil {
		t.Fatal(err)
	}
	if task, ok, err := s.ClaimBacklogQueueHead(ctx, "p", backlogNow, lease, ""); err != nil || !ok || task.ID != "a" {
		t.Fatalf("second claim: %s %v %v", task.ID, ok, err)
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
	if _, ok, err := s.ClaimBacklogQueueHead(ctx, "p", backlogNow, lease, ""); err != nil || ok {
		t.Fatalf("claim before backoff ends: %v %v, want neither task", ok, err)
	}
	if task, ok, err := s.ClaimBacklogQueueHead(ctx, "p", retryAt, lease, ""); err != nil || !ok || task.ID != "a" {
		t.Fatalf("claim at end of backoff: %s %v %v, want a", task.ID, ok, err)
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
		if task, ok, err := s.ClaimBacklogQueueHead(ctx, "p", backlogNow, backlogNow.Add(time.Minute), ""); err != nil || !ok || task.ID != id {
			t.Fatalf("claim %s: %s %v %v", id, task.ID, ok, err)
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
	second, err := s.ListBacklogTasks(ctx, domain.BacklogFilter{ProjectID: &project, IncludeHistory: true, Limit: 1, Offset: 1})
	if err != nil || len(second) != 1 || second[0].ID != all[1].ID {
		t.Fatalf("second page = %+v, %v; want %s", second, err, all[1].ID)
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
	for _, id := range []string{"running", "old"} {
		if _, err := s.EnqueueBacklogTask(ctx, domain.BacklogTask{
			ID: domain.BacklogTaskID(id), ProjectID: "p", Name: id, Prompt: id,
			Priority: domain.BacklogNormal, ExpiresAt: &past, CreatedBy: "human", CreatedAt: past,
		}); err != nil {
			t.Fatal(err)
		}
	}
	enqueueBacklog(t, s, "p", "fresh", domain.BacklogNormal)
	if task, ok, err := s.ClaimBacklogQueueHead(ctx, "p", past.Add(-time.Minute), backlogNow.Add(time.Minute), ""); err != nil || !ok || task.ID != "running" {
		t.Fatalf("claim before expiry: %s %v %v", task.ID, ok, err)
	}
	if ok, err := s.MarkBacklogTaskDispatched(ctx, "running", 1, backlogNow); err != nil || ok {
		t.Fatalf("dispatch after task expiry = %v %v, want refused", ok, err)
	}
	if task, ok, err := s.ClaimBacklogQueueHead(ctx, "p", backlogNow, backlogNow.Add(time.Minute), ""); err != nil || !ok || task.ID != "fresh" {
		t.Fatalf("claim skips expired head: %s %v %v", task.ID, ok, err)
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
		if task, ok, err := s.ClaimBacklogQueueHead(ctx, "p", launchedAt, launchedAt.Add(time.Minute), ""); err != nil || !ok || task.ID != domain.BacklogTaskID(id) {
			t.Fatalf("claim %s: %s %v %v", id, task.ID, ok, err)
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
	if task, ok, err := s.ClaimBacklogQueueHead(ctx, "p", backlogNow, backlogNow.Add(time.Minute), ""); err != nil || !ok || task.ID != "claimed" {
		t.Fatalf("claim claimed: %s %v %v", task.ID, ok, err)
	}
	if got := count(); got != 4 {
		t.Fatalf("with a manual session and a claimed launch = %d, want 4", got)
	}

	// An idle session launched inside the grace window still holds its slot.
	enqueueBacklog(t, s, "p", "fresh", domain.BacklogNormal)
	if task, ok, err := s.ClaimBacklogQueueHead(ctx, "p", backlogNow, backlogNow.Add(time.Minute), ""); err != nil || !ok || task.ID != "fresh" {
		t.Fatalf("claim fresh: %s %v %v", task.ID, ok, err)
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

func TestListBacklogIssueIDs(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	seedProject(t, s, "ao")
	seedProject(t, s, "other")
	add := func(project, id, issue string) {
		t.Helper()
		if _, err := s.EnqueueBacklogTask(ctx, domain.BacklogTask{
			ID: domain.BacklogTaskID(id), ProjectID: domain.ProjectID(project), Name: id, Prompt: id,
			IssueID: domain.IssueID(issue), Priority: domain.BacklogNormal, CreatedBy: "human", CreatedAt: backlogNow,
		}); err != nil {
			t.Fatalf("enqueue %s: %v", id, err)
		}
	}
	add("ao", "queued", "github:acme/demo#1")
	add("ao", "again", "github:acme/demo#1")
	add("ao", "removed", "github:acme/demo#2")
	add("ao", "no-issue", "")
	add("other", "elsewhere", "github:acme/demo#3")
	if ok, err := s.RemoveBacklogTask(ctx, "removed", backlogNow); err != nil || !ok {
		t.Fatalf("remove = %v, %v", ok, err)
	}
	got, err := s.ListBacklogIssueIDs(ctx, "ao")
	if err != nil || !slices.Equal(got, []domain.IssueID{"github:acme/demo#1"}) {
		t.Fatalf("backlog issues = %v, %v; want the one live ticket, once", got, err)
	}
}

func TestBacklogTaskKeepsItsOriginTurnAcrossRestart(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	s, err := sqlitetest.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	seedProject(t, s, "p")
	for id, turn := range map[string]string{"ended": "turn-1", "waiting": "turn-2", "other": "turn-9", "unclear": ""} {
		if _, err := s.EnqueueBacklogTask(ctx, domain.BacklogTask{
			ID: domain.BacklogTaskID(id), ProjectID: "p", Name: id, Prompt: "do " + id, Priority: domain.BacklogNormal,
			CreatedBy: "human", CreatedAt: backlogNow, OriginTurnID: turn,
		}); err != nil {
			t.Fatalf("enqueue %s: %v", id, err)
		}
	}
	if ok, err := s.FailBacklogTask(ctx, "ended", "boom", backlogNow); err != nil || !ok {
		t.Fatalf("fail = %v, %v", ok, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := sqlite.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })

	tasks, err := reopened.ListBacklogTasks(ctx, domain.BacklogFilter{OriginTurnIDs: []string{"turn-1", "turn-2"}, IncludeHistory: true})
	if err != nil {
		t.Fatal(err)
	}
	got := map[domain.BacklogTaskID]string{}
	for _, task := range tasks {
		got[task.ID] = task.OriginTurnID + " " + string(task.Status)
	}
	if want := map[domain.BacklogTaskID]string{"ended": "turn-1 failed", "waiting": "turn-2 queued"}; !maps.Equal(got, want) {
		t.Fatalf("tasks of the turns = %v, want %v", got, want)
	}
	if all, err := reopened.ListBacklogTasks(ctx, domain.BacklogFilter{IncludeHistory: true}); err != nil || len(all) != 4 {
		t.Fatalf("unfiltered list = %d tasks, %v; want 4", len(all), err)
	}
}
