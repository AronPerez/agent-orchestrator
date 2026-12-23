package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// EnqueueBacklogTask stores a new queued task at the end of the queue.
func (s *Store) EnqueueBacklogTask(ctx context.Context, task domain.BacklogTask) (domain.BacklogTask, error) {
	if task.ID == "" || task.ProjectID == "" {
		return domain.BacklogTask{}, errors.Errorf("backlog task id and project id are required")
	}
	if !task.Priority.Valid() {
		return domain.BacklogTask{}, errors.Errorf("backlog task priority %d is out of range", task.Priority)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	row, err := s.qw.InsertBacklogTask(ctx, gen.InsertBacklogTaskParams{
		ID: task.ID, ProjectID: task.ProjectID, Name: task.Name, Prompt: task.Prompt,
		IssueID: string(task.IssueID), Harness: string(task.Harness), Model: task.Model, Effort: task.Effort,
		Priority: int64(task.Priority), ExpiresAt: timePtrToNullTime(utcPtr(task.ExpiresAt)),
		CreatedBy: task.CreatedBy, CreatedAt: task.CreatedAt.UTC(), OriginTurnID: task.OriginTurnID,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return domain.BacklogTask{}, domain.ErrBacklogProjectUnavailable
	}
	if err != nil {
		return domain.BacklogTask{}, errors.Errorf("enqueue backlog task %s: %w", task.ID, err)
	}
	return backlogTaskFromGen(row), nil
}

// GetBacklogTask returns one task by id.
func (s *Store) GetBacklogTask(ctx context.Context, id domain.BacklogTaskID) (domain.BacklogTask, bool, error) {
	row, err := s.qr.GetBacklogTask(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.BacklogTask{}, false, nil
	}
	if err != nil {
		return domain.BacklogTask{}, false, errors.Errorf("get backlog task %s: %w", id, err)
	}
	return backlogTaskFromGen(row), true, nil
}

// ListBacklogTasks returns live tasks first, then queued tasks in start order,
// then (with IncludeHistory) ended tasks newest first.
func (s *Store) ListBacklogTasks(ctx context.Context, filter domain.BacklogFilter) ([]domain.BacklogTask, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = domain.BacklogPageSize
	}
	var project any
	if filter.ProjectID != nil {
		project = string(*filter.ProjectID)
	}
	var status any
	if filter.Status != nil {
		status = string(*filter.Status)
	}
	var originTurns any
	if filter.OriginTurnIDs != nil {
		encoded, err := json.Marshal(filter.OriginTurnIDs)
		if err != nil {
			return nil, errors.Errorf("encode origin turn ids: %w", err)
		}
		originTurns = string(encoded)
	}
	rows, err := s.qr.ListBacklogTasks(ctx, gen.ListBacklogTasksParams{
		ProjectID: project, TaskStatus: status, IncludeHistory: filter.IncludeHistory, OriginTurns: originTurns,
		RowLimit: limit, RowOffset: filter.Offset,
	})
	if err != nil {
		return nil, errors.Errorf("list backlog tasks: %w", err)
	}
	return backlogTasksFromGen(rows), nil
}

// ListBacklogIssueIDs returns the tickets the project's backlog holds or has
// already worked. Removed, failed and expired tasks are not included.
func (s *Store) ListBacklogIssueIDs(ctx context.Context, projectID domain.ProjectID) ([]domain.IssueID, error) {
	rows, err := s.qr.ListBacklogIssueIDs(ctx, projectID)
	if err != nil {
		return nil, errors.Errorf("list backlog issues of %s: %w", projectID, err)
	}
	ids := make([]domain.IssueID, len(rows))
	for i, row := range rows {
		ids[i] = domain.IssueID(row)
	}
	return ids, nil
}

// BacklogQueuePosition is the task's 1-based place in its project's queue.
func (s *Store) BacklogQueuePosition(ctx context.Context, task domain.BacklogTask) (int, error) {
	n, err := s.qr.BacklogQueuePosition(ctx, gen.BacklogQueuePositionParams{
		ProjectID: task.ProjectID, Priority: int64(task.Priority), QueueSeq: task.QueueSeq,
	})
	if err != nil {
		return 0, errors.Errorf("backlog queue position of %s: %w", task.ID, err)
	}
	return int(n), nil
}

// ListBacklogQueueProjects returns projects with queued tasks, including held queues.
func (s *Store) ListBacklogQueueProjects(ctx context.Context) ([]domain.ProjectID, error) {
	projects, err := s.qr.ListBacklogQueueProjects(ctx)
	if err != nil {
		return nil, errors.Errorf("list backlog queue projects: %w", err)
	}
	return projects, nil
}

// ClaimBacklogQueueHead claims the first unexpired task if its backoff has elapsed.
func (s *Store) ClaimBacklogQueueHead(ctx context.Context, project domain.ProjectID, now, leaseExpiresAt time.Time, onlyID domain.BacklogTaskID) (domain.BacklogTask, bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	row, err := s.qw.ClaimBacklogQueueHead(ctx, gen.ClaimBacklogQueueHeadParams{
		OnlyID:    onlyID,
		ProjectID: project, Now: timeToNullTime(now), LeaseExpiresAt: timeToNullTime(leaseExpiresAt),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return domain.BacklogTask{}, false, nil
	}
	if err != nil {
		return domain.BacklogTask{}, false, errors.Errorf("claim backlog queue head for %s: %w", project, err)
	}
	return backlogTaskFromGen(row), true, nil
}

// MarkBacklogTaskDispatched records that this claim is about to call Spawn.
func (s *Store) MarkBacklogTaskDispatched(ctx context.Context, id domain.BacklogTaskID, claimCount int64, now time.Time) (bool, error) {
	return s.backlogWrite("mark backlog task dispatched", id, func(q *gen.Queries) (int64, error) {
		return q.MarkBacklogTaskDispatched(ctx, gen.MarkBacklogTaskDispatchedParams{
			ID: id, ClaimCount: claimCount, Now: timeToNullTime(now),
		})
	})
}

// MarkBacklogTaskRunning links the launched session to a starting task.
func (s *Store) MarkBacklogTaskRunning(ctx context.Context, id domain.BacklogTaskID, sessionID domain.SessionID, now time.Time) (bool, error) {
	return s.backlogWrite("mark backlog task running", id, func(q *gen.Queries) (int64, error) {
		return q.MarkBacklogTaskRunning(ctx, gen.MarkBacklogTaskRunningParams{SessionID: &sessionID, Now: timeToNullTime(now), ID: id})
	})
}

// FinishBacklogTask records that a running task's session ended.
func (s *Store) FinishBacklogTask(ctx context.Context, id domain.BacklogTaskID, now time.Time) (bool, error) {
	return s.backlogWrite("finish backlog task", id, func(q *gen.Queries) (int64, error) {
		return q.FinishBacklogTask(ctx, gen.FinishBacklogTaskParams{Now: timeToNullTime(now), ID: id})
	})
}

// FailBacklogTask ends a queued, starting or running task with a reason.
func (s *Store) FailBacklogTask(ctx context.Context, id domain.BacklogTaskID, message string, now time.Time) (bool, error) {
	return s.backlogWrite("fail backlog task", id, func(q *gen.Queries) (int64, error) {
		return q.FailBacklogTask(ctx, gen.FailBacklogTaskParams{Now: timeToNullTime(now), ErrorMessage: message, ID: id})
	})
}

// ReleaseBacklogTask returns a starting task to the queue. countAttempt adds
// one failed launch; notBefore, when set, delays the next claim.
func (s *Store) ReleaseBacklogTask(ctx context.Context, id domain.BacklogTaskID, message string, notBefore *time.Time, countAttempt bool, now time.Time) (bool, error) {
	var delta int64
	if countAttempt {
		delta = 1
	}
	return s.backlogWrite("release backlog task", id, func(q *gen.Queries) (int64, error) {
		return q.ReleaseBacklogTask(ctx, gen.ReleaseBacklogTaskParams{
			NotBefore: timePtrToNullTime(utcPtr(notBefore)), ErrorMessage: message,
			AttemptDelta: delta, Now: now.UTC(), ID: id,
		})
	})
}

// RemoveBacklogTask takes a queued task off the queue. It returns false when
// the task is not queued (already starting, running or ended).
func (s *Store) RemoveBacklogTask(ctx context.Context, id domain.BacklogTaskID, now time.Time) (bool, error) {
	return s.backlogWrite("remove backlog task", id, func(q *gen.Queries) (int64, error) {
		return q.RemoveBacklogTask(ctx, gen.RemoveBacklogTaskParams{Now: timeToNullTime(now), ID: id})
	})
}

// BumpBacklogTask puts a queued task at the front of the given band.
func (s *Store) BumpBacklogTask(ctx context.Context, id domain.BacklogTaskID, priority domain.BacklogPriority, now time.Time) (domain.BacklogTask, bool, error) {
	if !priority.Valid() {
		return domain.BacklogTask{}, false, errors.Errorf("backlog task priority %d is out of range", priority)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := s.qw.BumpBacklogTask(ctx, gen.BumpBacklogTaskParams{Priority: int64(priority), Now: now.UTC(), ID: id})
	if err != nil {
		return domain.BacklogTask{}, false, errors.Errorf("bump backlog task %s: %w", id, err)
	}
	if n == 0 {
		return domain.BacklogTask{}, false, nil
	}
	row, err := s.qw.GetBacklogTask(ctx, id)
	if err != nil {
		return domain.BacklogTask{}, false, errors.Errorf("read bumped backlog task %s: %w", id, err)
	}
	return backlogTaskFromGen(row), true, nil
}

// ExpireBacklogTasks expires queued tasks past their expiry.
func (s *Store) ExpireBacklogTasks(ctx context.Context, now time.Time) (int64, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := s.qw.ExpireBacklogTasks(ctx, timeToNullTime(now))
	if err != nil {
		return 0, errors.Errorf("expire backlog tasks: %w", err)
	}
	return n, nil
}

// ListActiveBacklogTasks returns starting and running tasks.
func (s *Store) ListActiveBacklogTasks(ctx context.Context) ([]domain.BacklogTask, error) {
	rows, err := s.qr.ListActiveBacklogTasks(ctx)
	if err != nil {
		return nil, errors.Errorf("list active backlog tasks: %w", err)
	}
	return backlogTasksFromGen(rows), nil
}

// CountActiveBacklogSessions counts the project's filled backlog slots: claimed
// launches, and running tasks whose session is live, awake, local and either
// mid-task or launched after launchedAfter.
func (s *Store) CountActiveBacklogSessions(ctx context.Context, project domain.ProjectID, launchedAfter time.Time) (int, error) {
	n, err := s.qr.CountActiveBacklogSessions(ctx, gen.CountActiveBacklogSessionsParams{
		ProjectID: project, LaunchedAfter: timeToNullTime(launchedAfter),
	})
	if err != nil {
		return 0, errors.Errorf("count active backlog sessions for %s: %w", project, err)
	}
	return int(n), nil
}

func (s *Store) backlogWrite(what string, id domain.BacklogTaskID, write func(*gen.Queries) (int64, error)) (bool, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	n, err := write(s.qw)
	if err != nil {
		return false, errors.Errorf("%s %s: %w", what, id, err)
	}
	return n > 0, nil
}

func backlogTasksFromGen(rows []gen.BacklogTask) []domain.BacklogTask {
	tasks := make([]domain.BacklogTask, 0, len(rows))
	for _, row := range rows {
		tasks = append(tasks, backlogTaskFromGen(row))
	}
	return tasks
}

func backlogTaskFromGen(row gen.BacklogTask) domain.BacklogTask {
	return domain.BacklogTask{
		ID: row.ID, ProjectID: row.ProjectID, Name: row.Name, Prompt: row.Prompt,
		IssueID: domain.IssueID(row.IssueID), Harness: domain.AgentHarness(row.Harness),
		Model: row.Model, Effort: row.Effort,
		Priority: domain.BacklogPriority(row.Priority), QueueSeq: row.QueueSeq, Status: row.Status,
		ClaimCount: row.ClaimCount, AttemptCount: row.AttemptCount,
		NotBefore: nullTimeToTimePtr(row.NotBefore), ClaimedAt: nullTimeToTimePtr(row.ClaimedAt),
		DispatchedAt:   nullTimeToTimePtr(row.DispatchedAt),
		LeaseExpiresAt: nullTimeToTimePtr(row.LeaseExpiresAt), SessionID: row.SessionID,
		StartedAt: nullTimeToTimePtr(row.StartedAt), FinishedAt: nullTimeToTimePtr(row.FinishedAt),
		ExpiresAt: nullTimeToTimePtr(row.ExpiresAt), ErrorMessage: row.ErrorMessage,
		CreatedBy: row.CreatedBy, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		OriginTurnID: row.OriginTurnID,
	}
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}
