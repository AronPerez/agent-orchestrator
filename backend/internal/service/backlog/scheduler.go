package backlog

import (
	"context"
	"fmt"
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
	maxAttempts = 3
	// queueScanLimit bounds one tick's walk of the queue.
	queueScanLimit  = 200
	maxErrorBytes   = 512
	autoSpawnPaused = "AUTO_SPAWN_PAUSED"
	// spawnCreateFailed is the session service's code for a launch that failed
	// while creating its session row, before any agent process started. It is
	// the only launch failure proven not to have delivered the prompt.
	spawnCreateFailed = "SPAWN_CREATE_FAILED"
	requestIDPrefix   = "backlog:"
	missingSession    = "Linked session is missing"
	unlaunchedEnding  = "Session ended before its launch completed"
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

// Tick runs one scheduling pass at time at: reconcile, expire, then start
// queued tasks in (priority, queue order) while their project has free
// slots. Handled launch failures are logged and recorded on the task; only
// storage failures are returned.
func (s *Service) Tick(ctx context.Context, at time.Time) error {
	now := at.UTC()
	problems := []error{s.reconcileActive(ctx, now), s.expire(ctx, now)}
	queued, err := s.store.ListQueuedBacklogTasks(ctx, now, queueScanLimit)
	if err != nil {
		return errors.Join(append(problems, err)...)
	}
	pass := newPass(s, now)
	for _, task := range queued {
		if ctx.Err() != nil {
			problems = append(problems, ctx.Err())
			break
		}
		if !pass.admit(ctx, task.ProjectID) {
			continue
		}
		claimed, ok, err := s.store.ClaimBacklogTask(ctx, task.ID, now, now.Add(spawnLease))
		if err != nil {
			problems = append(problems, err)
			pass.hold(task.ProjectID)
			continue
		}
		if !ok {
			continue
		}
		pass.attempted[task.ProjectID]++
		if err := s.dispatch(ctx, claimed, now, pass); err != nil {
			problems = append(problems, err)
		}
	}
	return errors.Join(problems...)
}

// pass is one tick's per-project admission state. A project that is full
// (its remaining starts reach zero and never grow back within a tick) or held
// starts none of its remaining tasks this tick, so order inside one project is
// strict, while other projects keep going.
type pass struct {
	svc       *Service
	now       time.Time
	limits    map[domain.ProjectID]domain.AutomatedSessionLimits
	used      map[domain.ProjectID]int
	attempted map[domain.ProjectID]int
	held      map[domain.ProjectID]bool
}

func newPass(s *Service, now time.Time) *pass {
	return &pass{
		svc: s, now: now,
		limits: map[domain.ProjectID]domain.AutomatedSessionLimits{}, used: map[domain.ProjectID]int{},
		attempted: map[domain.ProjectID]int{}, held: map[domain.ProjectID]bool{},
	}
}

func (p *pass) hold(project domain.ProjectID) { p.held[project] = true }

func (p *pass) admit(ctx context.Context, project domain.ProjectID) bool {
	if p.held[project] {
		return false
	}
	limits, ok := p.limits[project]
	if !ok {
		var err error
		limits, err = p.load(ctx, project)
		if err != nil {
			p.svc.logger.Warn("backlog: skipping project", "project", project, "err", err)
			p.hold(project)
			return false
		}
		p.limits[project] = limits
	}
	return limits.RemainingStarts(p.used[project], p.attempted[project]) > 0
}

func (p *pass) load(ctx context.Context, project domain.ProjectID) (domain.AutomatedSessionLimits, error) {
	record, ok, err := p.svc.store.GetProject(ctx, string(project))
	if err != nil {
		return domain.AutomatedSessionLimits{}, err
	}
	if !ok {
		return domain.AutomatedSessionLimits{}, errors.Errorf("project not found")
	}
	if err := record.Config.Concurrency.Validate(); err != nil {
		return domain.AutomatedSessionLimits{}, errors.Errorf("concurrency: %w", err)
	}
	used, err := p.svc.store.CountActiveBacklogSessions(ctx, project, p.now.Add(-launchGrace))
	if err != nil {
		return domain.AutomatedSessionLimits{}, err
	}
	p.used[project] = used
	return record.Config.Concurrency.WithDefaults(), nil
}

// dispatch launches one claimed task and records the outcome.
func (s *Service) dispatch(ctx context.Context, task domain.BacklogTask, now time.Time, p *pass) error {
	if s.spawner == nil {
		_, err := s.store.ReleaseBacklogTask(ctx, task.ID, "Session spawner is unavailable", nil, false, now)
		p.hold(task.ProjectID)
		return err
	}
	session, _, _, spawnErr := s.spawner.Spawn(ctx, ports.SpawnConfig{
		ProjectID: task.ProjectID, IssueID: task.IssueID, Kind: domain.KindWorker, Harness: task.Harness,
		AgentConfig:    ports.AgentConfig{Model: task.Model, Effort: task.Effort},
		EffortOverride: task.Model != "" || task.Effort != "",
		Prompt:         task.Prompt, DisplayName: task.Name, DisplayNameExplicit: task.Name != "",
		CreatedBy:       domain.SessionCreatedByAutomation,
		ClientRequestID: requestID(task), ClientRequestHash: string(task.ID),
	})
	bg := context.WithoutCancel(ctx)
	if spawnErr == nil {
		_, err := s.store.MarkBacklogTaskRunning(bg, task.ID, session.ID, now)
		return err
	}
	s.logger.Warn("backlog: task launch failed", "task", task.ID, "project", task.ProjectID, "err", spawnErr)
	// Only a launch that never created its session row is safe to retry.
	if rec, ok, err := s.store.GetSessionByClientRequestID(bg, requestID(task)); err != nil {
		return err
	} else if ok {
		return s.settleCreatedLaunch(bg, task, rec, now)
	}
	var apiErr *apierr.Error
	switch {
	case errors.As(spawnErr, &apiErr) && apiErr.Code == autoSpawnPaused:
		// The breaker holds this launch configuration; it is not this task's
		// failure. Keep it queued with the reason and hold the project.
		p.hold(task.ProjectID)
		_, err := s.store.ReleaseBacklogTask(bg, task.ID, errorText(spawnErr), nil, false, now)
		return err
	case errors.As(spawnErr, &apiErr) && apiErr.Code == spawnCreateFailed:
		return s.retryOrFail(bg, task, spawnErr, now)
	case errors.As(spawnErr, &apiErr) && (apiErr.Kind == apierr.KindInvalid || apiErr.Kind == apierr.KindNotFound):
		_, err := s.store.FailBacklogTask(bg, task.ID, errorText(spawnErr), now)
		return err
	}
	_, err := s.store.FailBacklogTask(bg, task.ID, errorText(errors.New(ambiguousLaunch(spawnErr.Error()))), now)
	return err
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
	tasks, err := s.store.ListActiveBacklogTasks(ctx)
	if err != nil {
		return err
	}
	var problems []error
	for _, task := range tasks {
		var err error
		if task.Status == domain.BacklogStarting {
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
