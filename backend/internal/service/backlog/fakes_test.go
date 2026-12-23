package backlog

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// fakeStore mirrors the SQLite store's backlog semantics in memory: start
// order, conditional state changes, and the slot count.
type fakeStore struct {
	mu       sync.Mutex
	tasks    map[domain.BacklogTaskID]*domain.BacklogTask
	sessions map[domain.SessionID]*domain.SessionRecord
	projects map[string]domain.ProjectRecord
	nextSeq  int64
	nextSess int
}

func newFakeStore(projects ...domain.ProjectRecord) *fakeStore {
	f := &fakeStore{
		tasks:    map[domain.BacklogTaskID]*domain.BacklogTask{},
		sessions: map[domain.SessionID]*domain.SessionRecord{},
		projects: map[string]domain.ProjectRecord{},
	}
	for _, p := range projects {
		f.projects[p.ID] = p
	}
	return f
}

func project(id string, maxConcurrent, perPass int) domain.ProjectRecord {
	return domain.ProjectRecord{ID: id, Config: domain.ProjectConfig{
		Concurrency: domain.AutomatedSessionLimits{MaxConcurrent: maxConcurrent, MaxStartsPerPass: perPass},
	}}
}

func (f *fakeStore) EnqueueBacklogTask(_ context.Context, t domain.BacklogTask) (domain.BacklogTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if project, ok := f.projects[string(t.ProjectID)]; !ok || !project.ArchivedAt.IsZero() {
		return domain.BacklogTask{}, domain.ErrBacklogProjectUnavailable
	}
	if _, taken := f.tasks[t.ID]; taken {
		return domain.BacklogTask{}, fmt.Errorf("task %s: id already used", t.ID)
	}
	f.nextSeq++
	t.QueueSeq = f.nextSeq
	t.Status = domain.BacklogQueued
	t.UpdatedAt = t.CreatedAt
	f.tasks[t.ID] = &t
	return t, nil
}

func (f *fakeStore) GetBacklogTask(_ context.Context, id domain.BacklogTaskID) (domain.BacklogTask, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok {
		return domain.BacklogTask{}, false, nil
	}
	return *t, true, nil
}

func (f *fakeStore) sorted(keep func(domain.BacklogTask) bool) []domain.BacklogTask {
	var out []domain.BacklogTask
	for _, t := range f.tasks {
		if keep(*t) {
			out = append(out, *t)
		}
	}
	slices.SortFunc(out, func(a, b domain.BacklogTask) int {
		if a.Priority != b.Priority {
			return int(a.Priority - b.Priority)
		}
		return int(a.QueueSeq - b.QueueSeq)
	})
	return out
}

func (f *fakeStore) ListBacklogTasks(_ context.Context, filter domain.BacklogFilter) ([]domain.BacklogTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sorted(func(t domain.BacklogTask) bool {
		return (filter.ProjectID == nil || t.ProjectID == *filter.ProjectID) &&
			(filter.Status == nil || t.Status == *filter.Status) &&
			(filter.IncludeHistory || t.Status == domain.BacklogQueued || t.Status == domain.BacklogStarting || t.Status == domain.BacklogRunning)
	}), nil
}

func (f *fakeStore) ListBacklogQueueProjects(_ context.Context) ([]domain.ProjectID, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	seen := make(map[domain.ProjectID]bool)
	for _, t := range f.tasks {
		if t.Status == domain.BacklogQueued {
			seen[t.ProjectID] = true
		}
	}
	var projects []domain.ProjectID
	for id := range seen {
		projects = append(projects, id)
	}
	slices.Sort(projects)
	return projects, nil
}

func (f *fakeStore) BacklogQueuePosition(_ context.Context, task domain.BacklogTask) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, t := range f.tasks {
		if t.Status == domain.BacklogQueued && t.ProjectID == task.ProjectID &&
			(t.Priority < task.Priority || (t.Priority == task.Priority && t.QueueSeq <= task.QueueSeq)) {
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) transition(id domain.BacklogTaskID, from []domain.BacklogTaskStatus, apply func(*domain.BacklogTask)) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok || !slices.Contains(from, t.Status) {
		return false
	}
	apply(t)
	return true
}

func (f *fakeStore) ClaimBacklogQueueHead(_ context.Context, project domain.ProjectID, now, lease time.Time, onlyID domain.BacklogTaskID) (domain.BacklogTask, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	tasks := f.sorted(func(t domain.BacklogTask) bool {
		return t.ProjectID == project && t.Status == domain.BacklogQueued &&
			(t.ExpiresAt == nil || t.ExpiresAt.After(now))
	})
	if len(tasks) > 0 && onlyID != "" && tasks[0].ID != onlyID {
		return domain.BacklogTask{}, false, nil
	}
	if len(tasks) == 0 || (tasks[0].NotBefore != nil && tasks[0].NotBefore.After(now)) {
		return domain.BacklogTask{}, false, nil
	}
	t := f.tasks[tasks[0].ID]
	t.Status, t.ClaimCount, t.ClaimedAt, t.LeaseExpiresAt = domain.BacklogStarting, t.ClaimCount+1, &now, &lease
	return *t, true, nil
}

func (f *fakeStore) MarkBacklogTaskDispatched(_ context.Context, id domain.BacklogTaskID, claimCount int64, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	t, ok := f.tasks[id]
	if !ok || t.Status != domain.BacklogStarting || t.ClaimCount != claimCount || t.DispatchedAt != nil ||
		t.LeaseExpiresAt == nil || !t.LeaseExpiresAt.After(now) || (t.ExpiresAt != nil && !t.ExpiresAt.After(now)) {
		return false, nil
	}
	t.DispatchedAt = &now
	return true, nil
}

func (f *fakeStore) MarkBacklogTaskRunning(_ context.Context, id domain.BacklogTaskID, sid domain.SessionID, now time.Time) (bool, error) {
	return f.transition(id, []domain.BacklogTaskStatus{domain.BacklogStarting}, func(t *domain.BacklogTask) {
		t.Status, t.SessionID, t.StartedAt, t.LeaseExpiresAt, t.ErrorMessage = domain.BacklogRunning, &sid, &now, nil, ""
	}), nil
}

func (f *fakeStore) FinishBacklogTask(_ context.Context, id domain.BacklogTaskID, now time.Time) (bool, error) {
	return f.transition(id, []domain.BacklogTaskStatus{domain.BacklogRunning}, func(t *domain.BacklogTask) {
		t.Status, t.FinishedAt = domain.BacklogFinished, &now
	}), nil
}

func (f *fakeStore) FailBacklogTask(_ context.Context, id domain.BacklogTaskID, msg string, now time.Time) (bool, error) {
	return f.transition(id, []domain.BacklogTaskStatus{domain.BacklogQueued, domain.BacklogStarting, domain.BacklogRunning}, func(t *domain.BacklogTask) {
		t.Status, t.FinishedAt, t.ErrorMessage = domain.BacklogFailed, &now, msg
	}), nil
}

func (f *fakeStore) ReleaseBacklogTask(_ context.Context, id domain.BacklogTaskID, msg string, notBefore *time.Time, countAttempt bool, _ time.Time) (bool, error) {
	return f.transition(id, []domain.BacklogTaskStatus{domain.BacklogStarting}, func(t *domain.BacklogTask) {
		t.Status, t.ClaimedAt, t.LeaseExpiresAt, t.NotBefore, t.ErrorMessage = domain.BacklogQueued, nil, nil, notBefore, msg
		t.DispatchedAt = nil
		if countAttempt {
			t.AttemptCount++
		}
	}), nil
}

func (f *fakeStore) RemoveBacklogTask(_ context.Context, id domain.BacklogTaskID, now time.Time) (bool, error) {
	return f.transition(id, []domain.BacklogTaskStatus{domain.BacklogQueued}, func(t *domain.BacklogTask) {
		t.Status, t.FinishedAt = domain.BacklogRemoved, &now
	}), nil
}

func (f *fakeStore) BumpBacklogTask(_ context.Context, id domain.BacklogTaskID, p domain.BacklogPriority, _ time.Time) (domain.BacklogTask, bool, error) {
	f.mu.Lock()
	minSeq := int64(0)
	for _, t := range f.tasks {
		minSeq = min(minSeq, t.QueueSeq)
	}
	f.mu.Unlock()
	ok := f.transition(id, []domain.BacklogTaskStatus{domain.BacklogQueued}, func(t *domain.BacklogTask) {
		t.Priority, t.QueueSeq = p, minSeq-1
	})
	if !ok {
		return domain.BacklogTask{}, false, nil
	}
	t, _, _ := f.GetBacklogTask(context.Background(), id)
	return t, true, nil
}

func (f *fakeStore) ExpireBacklogTasks(_ context.Context, now time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for _, t := range f.tasks {
		if t.Status == domain.BacklogQueued && t.ExpiresAt != nil && !t.ExpiresAt.After(now) {
			t.Status, t.FinishedAt = domain.BacklogExpired, &now
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) ListActiveBacklogTasks(_ context.Context) ([]domain.BacklogTask, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sorted(func(t domain.BacklogTask) bool {
		return t.Status == domain.BacklogStarting || t.Status == domain.BacklogRunning
	}), nil
}

func (f *fakeStore) CountActiveBacklogSessions(_ context.Context, p domain.ProjectID, launchedAfter time.Time) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, t := range f.tasks {
		if t.ProjectID != p {
			continue
		}
		if t.Status == domain.BacklogStarting {
			n++
			continue
		}
		if t.Status != domain.BacklogRunning || t.SessionID == nil {
			continue
		}
		s, ok := f.sessions[*t.SessionID]
		if !ok || s.IsTerminated || s.MovedTo != nil || s.HibernatedAt != nil {
			continue
		}
		switch {
		case s.Activity.State == domain.ActivityActive, s.Activity.State == domain.ActivityWaitingInput, s.Activity.State == domain.ActivityBlocked:
			n++
		case t.StartedAt != nil && t.StartedAt.After(launchedAfter):
			n++
		}
	}
	return n, nil
}

func (f *fakeStore) GetProject(_ context.Context, id string) (domain.ProjectRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.projects[id]
	return p, ok, nil
}

func (f *fakeStore) GetSession(_ context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[id]
	if !ok {
		return domain.SessionRecord{}, false, nil
	}
	return *s, true, nil
}

func (f *fakeStore) GetSessionByClientRequestID(_ context.Context, key string) (domain.SessionRecord, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.sessions {
		if s.ClientRequestID == key {
			return *s, true, nil
		}
	}
	return domain.SessionRecord{}, false, nil
}

// addSession stores a session for a client request and returns its id.
func (f *fakeStore) addSession(cfg ports.SpawnConfig, committed bool) domain.SessionID {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextSess++
	id := domain.SessionID(fmt.Sprintf("%s-%d", cfg.ProjectID, f.nextSess))
	f.sessions[id] = &domain.SessionRecord{
		ID: id, ProjectID: cfg.ProjectID, Kind: cfg.Kind,
		Activity:        domain.Activity{State: domain.ActivityActive},
		ClientRequestID: cfg.ClientRequestID, ClientRequestCommitted: committed,
	}
	return id
}

func (f *fakeStore) setActivity(id domain.SessionID, state domain.ActivityState) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions[id].Activity.State = state
}

func (f *fakeStore) endSession(id domain.SessionID) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions[id].IsTerminated = true
}

func (f *fakeStore) status(id domain.BacklogTaskID) domain.BacklogTask {
	t, _, _ := f.GetBacklogTask(context.Background(), id)
	return t
}

// fakeSpawner records spawns in order. fail, when set, decides each spawn's
// error; a non-nil error with leaveSession creates an uncommitted session
// first, as a launch that failed after creating its row does (its prompt may
// or may not have been delivered). endLeftSession also ends that session, as
// the manager's own rollback does.
type fakeSpawner struct {
	store          *fakeStore
	mu             sync.Mutex
	spawned        []ports.SpawnConfig
	fail           func(ports.SpawnConfig) error
	leaveSession   bool
	endLeftSession bool
}

func (s *fakeSpawner) Spawn(_ context.Context, cfg ports.SpawnConfig) (domain.Session, int, int, error) {
	s.mu.Lock()
	s.spawned = append(s.spawned, cfg)
	fail := s.fail
	s.mu.Unlock()
	if fail != nil {
		if err := fail(cfg); err != nil {
			if s.leaveSession {
				id := s.store.addSession(cfg, false)
				if s.endLeftSession {
					s.store.endSession(id)
				}
			}
			return domain.Session{}, 0, 0, err
		}
	}
	id := s.store.addSession(cfg, true)
	return domain.Session{ID: id}, 0, 0, nil
}

func (s *fakeSpawner) prompts() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.spawned))
	for _, cfg := range s.spawned {
		out = append(out, cfg.Prompt)
	}
	return out
}
