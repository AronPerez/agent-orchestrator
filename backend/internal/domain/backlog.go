package domain

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// ErrBacklogProjectUnavailable means the project is missing or archived when queuing a task.
var ErrBacklogProjectUnavailable = errors.New("backlog project unavailable")

// BacklogTaskID identifies one queued unit of work in a project's backlog.
type BacklogTaskID string

// BacklogTaskStatus is the stored lifecycle of a backlog task. A queued task
// is not a session: this is its own durable fact, distinct from the derived
// session status.
type BacklogTaskStatus string

const (
	// BacklogQueued waits for the scheduler to find a free slot.
	BacklogQueued BacklogTaskStatus = "queued"
	// BacklogStarting has been claimed under a lease and is launching its session.
	BacklogStarting BacklogTaskStatus = "starting"
	// BacklogRunning has a launched session that has not ended.
	BacklogRunning BacklogTaskStatus = "running"
	// BacklogFinished means its session ended.
	BacklogFinished BacklogTaskStatus = "finished"
	// BacklogFailed could not be launched, or lost its session row.
	BacklogFailed BacklogTaskStatus = "failed"
	// BacklogRemoved was taken off the queue before it started.
	BacklogRemoved BacklogTaskStatus = "removed"
	// BacklogExpired stayed queued past its expiry.
	BacklogExpired BacklogTaskStatus = "expired"
)

// Valid reports whether s is a stored backlog lifecycle state.
func (s BacklogTaskStatus) Valid() bool {
	switch s {
	case BacklogQueued, BacklogStarting, BacklogRunning, BacklogFinished, BacklogFailed, BacklogRemoved, BacklogExpired:
		return true
	}
	return false
}

// BacklogHoldReason is why a project's next task is not being started.
type BacklogHoldReason string

const (
	// BacklogHoldMemory holds every start while memory pressure is critical.
	BacklogHoldMemory BacklogHoldReason = "memory_pressure"
	// BacklogHoldAccount holds a start whose account has used up a limit.
	BacklogHoldAccount BacklogHoldReason = "account_limit"
)

// BacklogHold says why a project's next task would not start now. It is derived
// when asked, never stored, and counts as no attempt. The tasks behind that one
// wait with it.
type BacklogHold struct {
	Reason  BacklogHoldReason
	Message string
	// Harness and ResetsAt describe an account hold.
	Harness  AgentHarness
	ResetsAt *time.Time
}

// BacklogPriority is a band. Lower values start first; inside a band tasks
// start in queue order.
type BacklogPriority int

// The four bands, in start order.
const (
	BacklogUrgent BacklogPriority = 0
	BacklogHigh   BacklogPriority = 1
	BacklogNormal BacklogPriority = 2
	BacklogLow    BacklogPriority = 3
)

var backlogPriorityNames = [...]string{"urgent", "high", "normal", "low"}

// Valid reports whether p is one of the four bands.
func (p BacklogPriority) Valid() bool { return p >= BacklogUrgent && p <= BacklogLow }

// String returns the band's CLI name.
func (p BacklogPriority) String() string {
	if !p.Valid() {
		return fmt.Sprintf("priority(%d)", int(p))
	}
	return backlogPriorityNames[p]
}

// ParseBacklogPriority reads a band name. Empty selects normal.
func ParseBacklogPriority(value string) (BacklogPriority, error) {
	name := strings.ToLower(strings.TrimSpace(value))
	if name == "" {
		return BacklogNormal, nil
	}
	for i, candidate := range backlogPriorityNames {
		if name == candidate {
			return BacklogPriority(i), nil
		}
	}
	return 0, errors.Errorf("unknown priority %q: use urgent, high, normal or low", value)
}

// DefaultBacklogExpiry is how long a task may wait in the queue before it
// expires, unless the task sets its own expiry.
const DefaultBacklogExpiry = 7 * 24 * time.Hour

// BacklogPageSize is the default and maximum public backlog page size.
const BacklogPageSize = 500

// BacklogTask is one queued unit of work and its outcome.
type BacklogTask struct {
	ID        BacklogTaskID     `json:"id"`
	ProjectID ProjectID         `json:"projectId"`
	Name      string            `json:"name"`
	Prompt    string            `json:"prompt"`
	IssueID   IssueID           `json:"issueId,omitempty"`
	Harness   AgentHarness      `json:"harness,omitempty"`
	Model     string            `json:"model,omitempty"`
	Effort    string            `json:"effort,omitempty"`
	Priority  BacklogPriority   `json:"priority"`
	QueueSeq  int64             `json:"queueSeq"`
	Status    BacklogTaskStatus `json:"status"`
	// ClaimCount numbers claims; each launch attempt uses a fresh client
	// request id built from it. AttemptCount counts failed launches only.
	ClaimCount     int64      `json:"claimCount"`
	AttemptCount   int64      `json:"attemptCount"`
	NotBefore      *time.Time `json:"notBefore,omitempty"`
	ClaimedAt      *time.Time `json:"claimedAt,omitempty"`
	DispatchedAt   *time.Time `json:"-"`
	LeaseExpiresAt *time.Time `json:"leaseExpiresAt,omitempty"`
	SessionID      *SessionID `json:"sessionId,omitempty"`
	StartedAt      *time.Time `json:"startedAt,omitempty"`
	FinishedAt     *time.Time `json:"finishedAt,omitempty"`
	ExpiresAt      *time.Time `json:"expiresAt,omitempty"`
	ErrorMessage   string     `json:"errorMessage,omitempty"`
	CreatedBy      string     `json:"createdBy"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	// OriginTurnID is the turn that queued the task, or empty when unclear.
	OriginTurnID string `json:"originTurnId,omitempty"`
}

// BacklogFilter selects tasks. By default only queued, starting and running
// tasks are listed; IncludeHistory adds ended ones.
type BacklogFilter struct {
	ProjectID      *ProjectID
	Status         *BacklogTaskStatus
	IncludeHistory bool
	Limit          int64
	Offset         int64
	// OriginTurnIDs, when set, keeps only tasks queued by one of these turns.
	OriginTurnIDs []string
}

// QueuedWorkReader returns the tasks queued by any of turnIDs, ended ones included.
type QueuedWorkReader func(ctx context.Context, turnIDs []string) ([]BacklogTask, error)
