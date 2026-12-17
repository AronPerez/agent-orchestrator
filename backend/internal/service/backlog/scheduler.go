package backlog

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

const (
	// spawnLease bounds how long a claim may stay starting before reconcile
	// treats the launch as interrupted.
	spawnLease = 2 * time.Minute
	// launchGrace keeps a just-launched session in its slot: a new session
	// row reads idle until its first turn reports activity.
	launchGrace = 2 * time.Minute
	// maxAttempts failed launches end a task as failed.
	maxAttempts      = 3
	maxErrorBytes    = 512
	autoSpawnPaused  = "AUTO_SPAWN_PAUSED"
	requestIDPrefix  = "backlog:"
	missingSession   = "Linked session is missing"
	unlaunchedEnding = "Session ended before its launch completed"
)

// ambiguousLaunch explains why a launch that may have started is never
// retried: an agent can receive its prompt before later launch steps fail (a
// TUI gets it when its pane is created), and the manager's rollback and
// startup reconciliation delete uncommitted seed rows, so neither an error
// nor a missing row proves the worker never acted on the task.
func ambiguousLaunch(cause string) string {
	// The explanation leads so the 512-byte cap can only shorten the cause.
	return "Launch did not complete; not retried, because the worker may already have received its prompt. Re-add the task if it still needs doing. Cause: " + cause
}

// retryBackoff is the wait before attempt n+1 after n failed launches.
var retryBackoff = []time.Duration{time.Minute, 5 * time.Minute}

// requestID is the launch's client request id. Each claim gets a fresh one,
// so a retry never collides with a half-launched earlier attempt.
func requestID(task domain.BacklogTask) string {
	return fmt.Sprintf("%s%s:%d", requestIDPrefix, task.ID, task.ClaimCount)
}

// Reconcile repairs interrupted claims, records ended sessions and expires
// stale tasks. It starts nothing; the first Tick does.
func (s *Service) Reconcile(ctx context.Context) error {
	now := s.clock().UTC()
	return errors.Join(s.reconcileActive(ctx, now), s.expire(ctx, now))
}

// Tick reconciles and expires tasks, then schedules one pass per project.
// The caller runs ticks serially. Launches in a project stay in queue order,
// while unrelated projects can make progress on this tick and later ticks.
func (s *Service) Tick(ctx context.Context, at time.Time) error {
	now := at.UTC()
	problems := []error{s.reconcileActive(ctx, now), s.expire(ctx, now)}
	projects, err := s.store.ListBacklogQueueProjects(ctx)
	if err != nil {
		return errors.Join(append(problems, err)...)
	}
	for _, project := range projects {
		if ctx.Err() != nil {
			return errors.Join(append(problems, ctx.Err())...)
		}
		finish := s.beginLaunch(project)
		if finish == nil {
			continue
		}
		s.launches.Go(func() {
			defer finish()
			if err := s.startProject(ctx, project); err != nil && !errors.Is(err, context.Canceled) {
				s.logger.Warn("backlog: project pass failed", "project", project, "err", err)
			}
		})
	}
	return errors.Join(problems...)
}

func (s *Service) beginLaunch(project domain.ProjectID) func() {
	s.launchMu.Lock()
	defer s.launchMu.Unlock()
	if s.launching[project] != nil || s.paused[project] > 0 {
		return nil
	}
	done := make(chan struct{})
	s.launching[project] = done
	return func() {
		s.launchMu.Lock()
		defer s.launchMu.Unlock()
		delete(s.launching, project)
		close(done)
	}
}

// WaitForLaunches drains the current passes after the caller stops ticking.
func (s *Service) WaitForLaunches() { s.launches.Wait() }

// PauseProject fences new passes and waits for the current pass to settle so
// project teardown sees every session that pass started.
func (s *Service) PauseProject(ctx context.Context, project domain.ProjectID) (resume func(), err error) {
	s.launchMu.Lock()
	s.paused[project]++
	done := s.launching[project]
	s.launchMu.Unlock()

	resume = func() {
		s.launchMu.Lock()
		defer s.launchMu.Unlock()
		s.paused[project]--
		if s.paused[project] == 0 {
			delete(s.paused, project)
		}
	}
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			resume()
			return nil, ctx.Err()
		}
	}
	return resume, nil
}

func (s *Service) startProject(ctx context.Context, project domain.ProjectID) error {
	record, ok, err := s.store.GetProject(ctx, string(project))
	if err != nil {
		return err
	}
	if !ok || !record.ArchivedAt.IsZero() {
		return nil
	}
	if err := record.Config.Concurrency.Validate(); err != nil {
		return errors.Errorf("concurrency: %w", err)
	}
	used, err := s.store.CountActiveBacklogSessions(ctx, project, s.clock().UTC().Add(-launchGrace))
	if err != nil {
		return err
	}
	for starts := record.Config.Concurrency.RemainingStarts(used, 0); starts > 0; {
		s.launchMu.Lock()
		paused := s.paused[project] > 0
		s.launchMu.Unlock()
		if paused {
			break
		}
		// Checked before the claim, so a hold touches no task and counts no
		// attempt; the whole queue waits behind its next task.
		head, ok, err := s.queueHead(ctx, project)
		if err != nil || !ok {
			return err
		}
		if hold := s.holdTask(ctx, record, head, true); hold != nil {
			s.logger.Debug("backlog: starts held", "project", project, "reason", hold.Reason)
			break
		}
		now := s.clock().UTC()
		task, ok, err := s.store.ClaimBacklogQueueHead(ctx, project, now, now.Add(spawnLease), head.ID)
		if err != nil {
			return err
		}
		if !ok {
			// Another task moved ahead during the check: judge that one.
			moved, queued, err := s.queueHead(ctx, project)
			if err != nil || !queued || moved.ID == head.ID {
				return err
			}
			continue
		}
		stop, err := s.dispatch(ctx, task)
		if err != nil || stop {
			return err
		}
		starts--
	}
	return nil
}

func (s *Service) startEnqueuedTask(ctx context.Context, task domain.BacklogTask) domain.BacklogTask {
	finish := s.beginLaunch(task.ProjectID)
	if finish == nil {
		return task
	}
	defer finish()
	used, limit, err := s.Slots(ctx, task.ProjectID)
	if err != nil || used >= limit {
		return task
	}
	record, ok, err := s.store.GetProject(ctx, string(task.ProjectID))
	if err != nil || !ok || s.holdTask(ctx, record, task, true) != nil {
		return task
	}
	now := s.clock().UTC()
	claim, ok, err := s.store.ClaimBacklogQueueHead(ctx, task.ProjectID, now, now.Add(spawnLease), task.ID)
	if err != nil || !ok {
		return task
	}
	if _, err := s.dispatch(ctx, claim); err != nil {
		s.logger.Warn("backlog: start on enqueue failed", "task", task.ID, "err", err)
	}
	if current, ok, err := s.store.GetBacklogTask(context.WithoutCancel(ctx), task.ID); err == nil && ok {
		return current
	}
	return claim
}

// dispatch reports whether this project should stop starting tasks this pass.
func (s *Service) dispatch(ctx context.Context, task domain.BacklogTask) (bool, error) {
	now := s.clock().UTC()
	bg := context.WithoutCancel(ctx)
	if s.spawner == nil {
		_, err := s.store.ReleaseBacklogTask(bg, task.ID, "Session spawner is unavailable", nil, false, now)
		return true, err
	}
	if err := ctx.Err(); err != nil {
		_, releaseErr := s.store.ReleaseBacklogTask(bg, task.ID, task.ErrorMessage, task.NotBefore, false, now)
		return true, releaseErr
	}
	marked, err := s.store.MarkBacklogTaskDispatched(ctx, task.ID, task.ClaimCount, now)
	if err != nil {
		return true, err
	}
	if !marked {
		_, err := s.store.ReleaseBacklogTask(bg, task.ID, task.ErrorMessage, task.NotBefore, false, now)
		return true, err
	}
	var parent domain.SessionID
	if task.CreatedBy != "human" {
		parent = domain.SessionID(task.CreatedBy)
	}
	session, _, _, spawnErr := s.spawner.Spawn(ctx, ports.SpawnConfig{
		ProjectID: task.ProjectID, IssueID: task.IssueID, Kind: domain.KindWorker, Harness: task.Harness,
		ParentSessionID: parent, RequireParentSession: parent != "",
		AgentConfig:    ports.AgentConfig{Model: task.Model, Effort: task.Effort},
		EffortOverride: task.Model != "" || task.Effort != "",
		Prompt:         task.Prompt, DisplayName: task.Name, DisplayNameExplicit: task.Name != "",
		CreatedBy:       domain.SessionCreatedByAutomation,
		ClientRequestID: requestID(task), ClientRequestHash: string(task.ID),
	})
	now = s.clock().UTC()
	if spawnErr == nil {
		_, err := s.store.MarkBacklogTaskRunning(bg, task.ID, session.ID, now)
		return false, err
	}
	var canceledBeforeLaunch *ports.SpawnCanceledBeforeLaunchError
	if errors.As(spawnErr, &canceledBeforeLaunch) {
		_, err := s.store.ReleaseBacklogTask(bg, task.ID, task.ErrorMessage, task.NotBefore, false, now)
		return true, err
	}
	s.logger.Warn("backlog: task launch failed", "task", task.ID, "project", task.ProjectID, "err", spawnErr)
	if rec, ok, err := s.store.GetSessionByClientRequestID(bg, requestID(task)); err != nil {
		return true, err
	} else if ok {
		return false, s.settleCreatedLaunch(bg, task, rec, now)
	}
	var apiErr *apierr.Error
	errors.As(spawnErr, &apiErr)
	switch {
	case apiErr != nil && apiErr.Code == autoSpawnPaused:
		// The breaker holds this launch configuration; it is not this task's
		// failure. Keep it queued with the reason and hold the project.
		_, err := s.store.ReleaseBacklogTask(bg, task.ID, errorText(spawnErr), nil, false, now)
		return true, err
	case apiErr != nil && safeToRetry(apiErr.Code):
		return int(task.AttemptCount)+1 < maxAttempts, s.retryOrFail(bg, task, spawnErr, now)
	case apiErr != nil && (apiErr.Kind == apierr.KindInvalid || apiErr.Kind == apierr.KindNotFound):
		_, err := s.store.FailBacklogTask(bg, task.ID, errorText(spawnErr), now)
		return false, err
	}
	_, err = s.store.FailBacklogTask(bg, task.ID, errorText(errors.New(ambiguousLaunch(spawnErr.Error()))), now)
	return false, err
}

// Retry only stage codes that the session manager emits before starting an agent.
func safeToRetry(code string) bool {
	switch code {
	case "SPAWN_CREATE_FAILED", "SPAWN_PROMPT_FAILED", "SPAWN_SYSTEM_PROMPT_FAILED",
		"WORKSPACE_CREATE_FAILED", "WORKSPACE_PROVISION_FAILED", "SPAWN_BROWSER_CAPABILITY_FAILED",
		"SPAWN_PREPARE_FAILED", "SPAWN_PROMPT_DELIVERY_FAILED", "SPAWN_LAUNCH_COMMAND_FAILED",
		"SPAWN_SUPERVISOR_FAILED", "SPAWN_PREPARE_LAUNCH_FAILED":
		return true
	default:
		return false
	}
}

// settleCreatedLaunch decides a claim whose session row exists. The manager
// delivers the prompt before it commits the launch, so even an uncommitted
// row may have a worker acting on the task: a live row is adopted (it holds
// its slot, and its outcome is decided when it ends) and an ended one fails
// without a retry. Neither is ever killed or relaunched.
func (s *Service) settleCreatedLaunch(ctx context.Context, task domain.BacklogTask, rec domain.SessionRecord, now time.Time) error {
	if rec.ClientRequestCommitted || !rec.IsTerminated {
		if _, err := s.store.MarkBacklogTaskRunning(ctx, task.ID, rec.ID, now); err != nil {
			return err
		}
		task.Status, task.SessionID = domain.BacklogRunning, &rec.ID
		return s.reconcileRunning(ctx, task, now)
	}
	s.logger.Warn("backlog: launch interrupted after its session was created; not retrying", "task", task.ID, "session", rec.ID)
	_, err := s.store.FailBacklogTask(ctx, task.ID, ambiguousLaunch("session "+string(rec.ID)+" ended before its launch was committed"), now)
	return err
}

func (s *Service) retryOrFail(ctx context.Context, task domain.BacklogTask, cause error, now time.Time) error {
	failures := int(task.AttemptCount) + 1
	if failures >= maxAttempts {
		_, err := s.store.FailBacklogTask(ctx, task.ID, errorText(cause), now)
		return err
	}
	retryAt := now.Add(retryBackoff[failures-1])
	_, err := s.store.ReleaseBacklogTask(ctx, task.ID, errorText(cause), &retryAt, true, now)
	return err
}

// reconcileActive projects session state onto starting and running tasks.
func (s *Service) reconcileActive(ctx context.Context, now time.Time) error {
	// Preserve launches observed on either side of the active-task read.
	s.launchMu.Lock()
	launching := maps.Clone(s.launching)
	s.launchMu.Unlock()
	tasks, err := s.store.ListActiveBacklogTasks(ctx)
	if err != nil {
		return err
	}
	s.launchMu.Lock()
	maps.Copy(launching, s.launching)
	s.launchMu.Unlock()
	var problems []error
	for _, task := range tasks {
		var err error
		if task.Status == domain.BacklogStarting {
			if launching[task.ProjectID] != nil {
				continue
			}
			err = s.reconcileStarting(ctx, task, now)
		} else {
			err = s.reconcileRunning(ctx, task, now)
		}
		if err != nil {
			problems = append(problems, errors.Errorf("backlog task %s: %w", task.ID, err))
		}
	}
	return errors.Join(problems...)
}

func (s *Service) reconcileStarting(ctx context.Context, task domain.BacklogTask, now time.Time) error {
	rec, ok, err := s.store.GetSessionByClientRequestID(ctx, requestID(task))
	if err != nil {
		return err
	}
	if ok {
		return s.settleCreatedLaunch(ctx, task, rec, now)
	}
	if task.DispatchedAt == nil {
		_, err := s.store.ReleaseBacklogTask(ctx, task.ID, task.ErrorMessage, task.NotBefore, false, now)
		return err
	}
	if task.LeaseExpiresAt == nil || task.LeaseExpiresAt.After(now) {
		return nil
	}
	// The daemon stopped mid-launch. A missing row is not proof the prompt was
	// never delivered: startup reconciliation deletes uncommitted seeds.
	_, err = s.store.FailBacklogTask(ctx, task.ID, ambiguousLaunch("the daemon stopped while it was starting"), now)
	return err
}

func (s *Service) reconcileRunning(ctx context.Context, task domain.BacklogTask, now time.Time) error {
	if task.SessionID == nil {
		_, err := s.store.FailBacklogTask(ctx, task.ID, missingSession, now)
		return err
	}
	rec, ok, err := s.store.GetSession(ctx, *task.SessionID)
	if err != nil {
		return err
	}
	switch {
	case !ok:
		_, err = s.store.FailBacklogTask(ctx, task.ID, missingSession, now)
	case !rec.IsTerminated:
		return nil
	case !rec.ClientRequestCommitted:
		_, err = s.store.FailBacklogTask(ctx, task.ID, unlaunchedEnding, now)
	default:
		_, err = s.store.FinishBacklogTask(ctx, task.ID, now)
	}
	return err
}

func (s *Service) expire(ctx context.Context, now time.Time) error {
	n, err := s.store.ExpireBacklogTasks(ctx, now)
	if n > 0 {
		s.logger.Info("backlog: expired queued tasks", "count", n)
	}
	return err
}

// errorText collapses whitespace and bounds the stored reason.
func errorText(err error) string {
	text := strings.Join(strings.Fields(err.Error()), " ")
	if len(text) <= maxErrorBytes {
		return text
	}
	cut := maxErrorBytes
	for cut > 0 && !utf8RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }
