// Package backlog keeps each project's queue of worker tasks and starts them,
// in a fixed order, while the project has free backlog slots. No model takes
// part in ordering or timing: the orchestrator agent decides what should be
// done and how urgent it is; this package decides when it starts.
package backlog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/trackerref"
)

// maxNameRunes matches the `ao spawn --name` limit.
const maxNameRunes = 100

// Store is the durable state the backlog reads and writes.
type Store interface {
	EnqueueBacklogTask(context.Context, domain.BacklogTask) (domain.BacklogTask, error)
	GetBacklogTask(context.Context, domain.BacklogTaskID) (domain.BacklogTask, bool, error)
	ListBacklogTasks(context.Context, domain.BacklogFilter) ([]domain.BacklogTask, error)
	ListBacklogQueueProjects(context.Context) ([]domain.ProjectID, error)
	BacklogQueuePosition(context.Context, domain.BacklogTask) (int, error)
	ClaimBacklogQueueHead(context.Context, domain.ProjectID, time.Time, time.Time, domain.BacklogTaskID) (domain.BacklogTask, bool, error)
	MarkBacklogTaskDispatched(context.Context, domain.BacklogTaskID, int64, time.Time) (bool, error)
	MarkBacklogTaskRunning(context.Context, domain.BacklogTaskID, domain.SessionID, time.Time) (bool, error)
	FinishBacklogTask(context.Context, domain.BacklogTaskID, time.Time) (bool, error)
	FailBacklogTask(context.Context, domain.BacklogTaskID, string, time.Time) (bool, error)
	ReleaseBacklogTask(context.Context, domain.BacklogTaskID, string, *time.Time, bool, time.Time) (bool, error)
	RemoveBacklogTask(context.Context, domain.BacklogTaskID, time.Time) (bool, error)
	BumpBacklogTask(context.Context, domain.BacklogTaskID, domain.BacklogPriority, time.Time) (domain.BacklogTask, bool, error)
	ExpireBacklogTasks(context.Context, time.Time) (int64, error)
	ListActiveBacklogTasks(context.Context) ([]domain.BacklogTask, error)
	CountActiveBacklogSessions(context.Context, domain.ProjectID, time.Time) (int, error)
	GetProject(context.Context, string) (domain.ProjectRecord, bool, error)
	GetSession(context.Context, domain.SessionID) (domain.SessionRecord, bool, error)
	GetSessionByClientRequestID(context.Context, string) (domain.SessionRecord, bool, error)
}

// SessionSpawner is the session service's launch boundary. The backlog never
// kills a session: once a launch has created its row, the worker may already
// be acting on the task.
type SessionSpawner interface {
	Spawn(context.Context, ports.SpawnConfig) (domain.Session, int, int, error)
}

// Deps wires a Service. Clock, NewID and Logger have defaults.
type Deps struct {
	Store   Store
	Spawner SessionSpawner
	// Tracker lists tickets; nil when no tracker has credentials.
	Tracker ports.Tracker
	// Capacity holds starts back; nil holds nothing.
	Capacity Capacity
	Clock    func() time.Time
	NewID    func() string
	Logger   *slog.Logger
}

// Service owns the backlog queue and its scheduler.
type Service struct {
	store    Store
	spawner  SessionSpawner
	tracker  ports.Tracker
	capacity Capacity
	clock    func() time.Time
	newID    func() string
	logger   *slog.Logger
	nudges   chan struct{}

	launchMu  sync.Mutex
	launching map[domain.ProjectID]chan struct{}
	paused    map[domain.ProjectID]int
	launches  sync.WaitGroup
}

// New returns a backlog service.
func New(deps Deps) *Service {
	if deps.Clock == nil {
		deps.Clock = time.Now
	}
	if deps.NewID == nil {
		deps.NewID = func() string { return strings.ReplaceAll(uuid.NewString(), "-", "")[:12] }
	}
	if deps.Logger == nil {
		deps.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Service{
		store: deps.Store, spawner: deps.Spawner, tracker: deps.Tracker, capacity: deps.Capacity, clock: deps.Clock, newID: deps.NewID,
		logger: deps.Logger, nudges: make(chan struct{}, 1),
		launching: make(map[domain.ProjectID]chan struct{}), paused: make(map[domain.ProjectID]int),
	}
}

// EnqueueInput is one task to queue.
type EnqueueInput struct {
	ProjectID domain.ProjectID
	Name      string
	Prompt    string
	IssueID   domain.IssueID
	Harness   domain.AgentHarness
	Model     string
	Effort    string
	Priority  domain.BacklogPriority
	// ExpiresIn is how long the task may wait in the queue. Zero selects
	// domain.DefaultBacklogExpiry.
	ExpiresIn time.Duration
	// CreatedBy is the calling session id, or "human".
	CreatedBy string
	// StartIfAvailable tries one launch if this task is at the head and has a slot.
	StartIfAvailable bool
	// OriginTurnID is the caller's running turn or, after a wake, the turn
	// that ran its last message. It is empty when unclear.
	OriginTurnID string
	// ClientRequestID, when set, makes the same request in the same project
	// name one task.
	ClientRequestID string
}

// Enqueue persists a task and optionally tries to launch it. Once committed,
// it returns the task's ID even if the launch or a supplementary read fails.
func (s *Service) Enqueue(ctx context.Context, in EnqueueInput) (domain.BacklogTask, int, error) {
	in.Prompt = strings.TrimSpace(in.Prompt)
	in.Name = strings.TrimSpace(in.Name)
	switch {
	case in.Prompt == "":
		return domain.BacklogTask{}, 0, apierr.Invalid("BACKLOG_PROMPT_REQUIRED", "A backlog task needs a prompt.", nil)
	case utf8.RuneCountInString(in.Name) > maxNameRunes:
		return domain.BacklogTask{}, 0, apierr.Invalid("BACKLOG_NAME_TOO_LONG", "A backlog task name must be 100 characters or fewer.", nil)
	case !in.Priority.Valid():
		return domain.BacklogTask{}, 0, apierr.Invalid("BACKLOG_PRIORITY_INVALID", "Priority must be urgent, high, normal or low.", nil)
	case in.ExpiresIn < 0:
		return domain.BacklogTask{}, 0, apierr.Invalid("BACKLOG_EXPIRY_INVALID", "Expiry must be a positive duration.", nil)
	}
	if in.CreatedBy != "" && in.CreatedBy != "human" {
		if _, ok, err := s.store.GetSession(ctx, domain.SessionID(in.CreatedBy)); err != nil {
			return domain.BacklogTask{}, 0, err
		} else if !ok {
			return domain.BacklogTask{}, 0, apierr.NotFound("BACKLOG_CREATOR_NOT_FOUND", "The session queuing this task no longer exists.")
		}
	}
	if in.ExpiresIn == 0 {
		in.ExpiresIn = domain.DefaultBacklogExpiry
	}
	if in.CreatedBy == "" {
		in.CreatedBy = "human"
	}
	// A short id means the project's repository as it is now, so write it in full.
	if in.IssueID != "" {
		if project, ok, err := s.store.GetProject(ctx, string(in.ProjectID)); err != nil {
			return domain.BacklogTask{}, 0, err
		} else if ok {
			if canonical, ok := trackerref.Resolve(in.IssueID, project); ok {
				in.IssueID = canonical
			}
		}
	}
	now := s.clock().UTC()
	expires := now.Add(in.ExpiresIn)
	id := domain.BacklogTaskID("task-" + s.newID())
	if in.ClientRequestID != "" {
		id = requestTaskID(in.ProjectID, in.ClientRequestID)
		if task, found, err := s.replay(ctx, id, in); err != nil || found {
			return s.enqueued(ctx, task, err)
		}
	}
	task, err := s.store.EnqueueBacklogTask(ctx, domain.BacklogTask{
		ID: id, ProjectID: in.ProjectID,
		Name: in.Name, Prompt: in.Prompt, IssueID: in.IssueID,
		Harness: in.Harness, Model: in.Model, Effort: in.Effort, Priority: in.Priority,
		ExpiresAt: &expires, CreatedBy: in.CreatedBy, CreatedAt: now, OriginTurnID: in.OriginTurnID,
	})
	if err != nil && in.ClientRequestID != "" {
		// The same request can arrive again while the first is being stored.
		if stored, found, replayErr := s.replay(ctx, id, in); replayErr != nil || found {
			return s.enqueued(ctx, stored, replayErr)
		}
	}
	if errors.Is(err, domain.ErrBacklogProjectUnavailable) {
		return domain.BacklogTask{}, 0, apierr.NotFound("PROJECT_NOT_FOUND", "Project "+string(in.ProjectID)+" was not found.")
	}
	if err != nil {
		return domain.BacklogTask{}, 0, err
	}
	defer s.Nudge()
	if in.StartIfAvailable {
		task = s.startEnqueuedTask(ctx, task)
	}
	return s.enqueued(ctx, task, nil)
}

// enqueued adds a queued task's position to an enqueue result.
func (s *Service) enqueued(ctx context.Context, task domain.BacklogTask, err error) (domain.BacklogTask, int, error) {
	if err != nil || task.Status != domain.BacklogQueued {
		return task, 0, err
	}
	pos, err := s.QueuePosition(ctx, task)
	if err != nil {
		s.logger.Warn("backlog: could not read position after enqueue", "task", task.ID, "err", err)
		return task, 0, nil
	}
	return task, pos, nil
}

// requestTaskID is the task one request id names in one project.
func requestTaskID(project domain.ProjectID, requestID string) domain.BacklogTaskID {
	sum := sha256.Sum256([]byte(string(project) + "\x00" + requestID))
	return domain.BacklogTaskID("task-" + hex.EncodeToString(sum[:6]))
}

// replay returns the task an earlier request stored under this id, as it is
// now, or a conflict when that request asked for other work. Priority and
// expiry are not compared: they say when a task may start, not what it does,
// and a queued task's priority can be changed after it is stored.
func (s *Service) replay(ctx context.Context, id domain.BacklogTaskID, in EnqueueInput) (domain.BacklogTask, bool, error) {
	task, found, err := s.store.GetBacklogTask(ctx, id)
	if err != nil || !found {
		return domain.BacklogTask{}, false, err
	}
	if task.ProjectID != in.ProjectID || task.Name != in.Name || task.Prompt != in.Prompt || task.IssueID != in.IssueID ||
		task.Harness != in.Harness || task.Model != in.Model || task.Effort != in.Effort {
		return domain.BacklogTask{}, false, apierr.Conflict("BACKLOG_REQUEST_CONFLICT",
			"That request id already belongs to backlog task "+string(task.ID)+", which asks for other work. Use a new id.",
			map[string]any{"taskId": string(task.ID)})
	}
	return task, true, nil
}

// List returns tasks per filter.
func (s *Service) List(ctx context.Context, filter domain.BacklogFilter) ([]domain.BacklogTask, error) {
	return s.store.ListBacklogTasks(ctx, filter)
}

// QueuePosition returns the task's one-based position in its project.
func (s *Service) QueuePosition(ctx context.Context, task domain.BacklogTask) (int, error) {
	return s.store.BacklogQueuePosition(ctx, task)
}

// Remove takes a queued task off the queue. A task that already started is
// managed through its session instead.
func (s *Service) Remove(ctx context.Context, id domain.BacklogTaskID) error {
	task, err := s.queued(ctx, id)
	if err != nil {
		return err
	}
	ok, err := s.store.RemoveBacklogTask(ctx, id, s.clock().UTC())
	if err != nil {
		return err
	}
	if !ok {
		return notQueued(task)
	}
	s.Nudge()
	return nil
}

// Bump moves a queued task to the front of its band, or of priority's band
// when priority is set. It returns the task and its new position.
func (s *Service) Bump(ctx context.Context, id domain.BacklogTaskID, priority *domain.BacklogPriority) (domain.BacklogTask, int, error) {
	task, err := s.queued(ctx, id)
	if err != nil {
		return domain.BacklogTask{}, 0, err
	}
	band := task.Priority
	if priority != nil {
		if !priority.Valid() {
			return domain.BacklogTask{}, 0, apierr.Invalid("BACKLOG_PRIORITY_INVALID", "Priority must be urgent, high, normal or low.", nil)
		}
		band = *priority
	}
	bumped, ok, err := s.store.BumpBacklogTask(ctx, id, band, s.clock().UTC())
	if err != nil {
		return domain.BacklogTask{}, 0, err
	}
	if !ok {
		return domain.BacklogTask{}, 0, notQueued(task)
	}
	pos, err := s.store.BacklogQueuePosition(ctx, bumped)
	if err != nil {
		return domain.BacklogTask{}, 0, err
	}
	s.Nudge()
	return bumped, pos, nil
}

// Slots reports how many of the project's backlog slots are filled now, and
// its limit.
func (s *Service) Slots(ctx context.Context, projectID domain.ProjectID) (used, limit int, err error) {
	project, ok, err := s.store.GetProject(ctx, string(projectID))
	if err != nil {
		return 0, 0, err
	}
	if !ok {
		return 0, 0, apierr.NotFound("PROJECT_NOT_FOUND", "Project "+string(projectID)+" was not found.")
	}
	used, err = s.store.CountActiveBacklogSessions(ctx, projectID, s.clock().UTC().Add(-launchGrace))
	if err != nil {
		return 0, 0, err
	}
	return used, project.Config.Concurrency.WithDefaults().MaxConcurrent, nil
}

// Nudge asks the scheduler to tick soon. It never blocks; nudges coalesce.
func (s *Service) Nudge() {
	select {
	case s.nudges <- struct{}{}:
	default:
	}
}

// Nudges delivers coalesced nudges to the scheduler loop.
func (s *Service) Nudges() <-chan struct{} { return s.nudges }

func (s *Service) queued(ctx context.Context, id domain.BacklogTaskID) (domain.BacklogTask, error) {
	task, ok, err := s.store.GetBacklogTask(ctx, id)
	if err != nil {
		return domain.BacklogTask{}, err
	}
	if !ok {
		return domain.BacklogTask{}, apierr.NotFound("BACKLOG_TASK_NOT_FOUND", "Backlog task "+string(id)+" was not found.")
	}
	if task.Status != domain.BacklogQueued {
		return domain.BacklogTask{}, notQueued(task)
	}
	return task, nil
}

func notQueued(task domain.BacklogTask) error {
	message := "Backlog task " + string(task.ID) + " is " + string(task.Status) + ", not queued."
	if task.SessionID != nil {
		message += " End session " + string(*task.SessionID) + " instead."
	}
	return apierr.Conflict("BACKLOG_TASK_NOT_QUEUED", message, map[string]any{"status": string(task.Status)})
}
