package domain

import (
	"context"
	"time"
)

// SwarmState is how a whole swarm stands; only open may still change.
type SwarmState string

// The states a swarm is in.
const (
	SwarmOpen    SwarmState = "open"
	SwarmDone    SwarmState = "done"
	SwarmFailed  SwarmState = "failed"
	SwarmStopped SwarmState = "stopped"
)

// SwarmWorkerState is how one started worker stands.
type SwarmWorkerState string

// The states one worker of a swarm is in.
const (
	SwarmWorkerWorking  SwarmWorkerState = "working"
	SwarmWorkerFinished SwarmWorkerState = "finished"
	SwarmWorkerFailed   SwarmWorkerState = "failed"
	SwarmWorkerStopped  SwarmWorkerState = "stopped"
)

// SwarmReasonCode names a reason the service gives itself; a reported reason
// is free text in Reason. Readers must allow for codes added later.
type SwarmReasonCode string

// The reasons the service gives.
const (
	SwarmReasonSessionDeleted     SwarmReasonCode = "session_deleted"
	SwarmReasonGoalSessionDeleted SwarmReasonCode = "goal_session_deleted"
	SwarmReasonNeverStarted       SwarmReasonCode = "never_started"
)

// SwarmInexactReason names why a token total is not exact. Readers must allow
// for codes added later.
type SwarmInexactReason string

// The reasons a total is not exact.
const (
	SwarmInexactMissingCounts      SwarmInexactReason = "missing_counts"
	SwarmInexactUnrecordedMessages SwarmInexactReason = "unrecorded_messages"
	SwarmInexactOtherWork          SwarmInexactReason = "other_work"
	SwarmInexactSubagents          SwarmInexactReason = "subagents"
)

// Enum lists the known reasons in the API schema, on each item of the list.
func (SwarmInexactReason) Enum() []any {
	return []any{SwarmInexactMissingCounts, SwarmInexactUnrecordedMessages, SwarmInexactOtherWork, SwarmInexactSubagents}
}

// Swarm is the record of one goal and the workers it started.
type Swarm struct {
	ID                 string          `json:"id"`
	ProjectID          ProjectID       `json:"projectId"`
	ClientMessageID    string          `json:"clientMessageId"`
	RecipientSessionID SessionID       `json:"recipientSessionId" description:"The session that holds the goal now."`
	SentToSessionID    SessionID       `json:"sentToSessionId" description:"The session the goal was first sent to."`
	AskedBySessionID   SessionID       `json:"askedBySessionId,omitempty" description:"The session that sent the goal; absent for a person."`
	AskedByName        string          `json:"askedByName,omitempty"`
	AskedByAgent       bool            `json:"-"` // Also an agent with no session id here.
	StartedInSessionID SessionID       `json:"startedInSessionId,omitempty" description:"The chat where a person pressed Start swarm."`
	StartedInName      string          `json:"startedInName,omitempty"`
	StartedFrom        string          `json:"startedFrom,omitempty" enum:"new_task,command" description:"Where a person asked; absent when unknown."`
	Goal               string          `json:"goal"`
	TurnID             string          `json:"turnId"`
	RequestedAt        time.Time       `json:"requestedAt"`
	EndedAt            *time.Time      `json:"endedAt,omitempty"`
	State              SwarmState      `json:"state" enum:"open,done,failed,stopped"`
	Reason             string          `json:"reason,omitempty" description:"Free text an agent reported."`
	ReasonCode         SwarmReasonCode `json:"reasonCode,omitempty" enum:"goal_session_deleted" description:"A reason the service gives itself. Allow for codes added later."`
	StoppedBySessionID SessionID       `json:"stoppedBySessionId,omitempty" description:"The session that stopped it; absent for a person."`
	Result             string          `json:"result,omitempty" description:"The last answer the goal's session gave."`
	Workers            []SwarmWorker   `json:"workers"`
}

// SwarmWorker is one worker of a swarm, copied so it outlives the session.
type SwarmWorker struct {
	SessionID     SessionID     `json:"sessionId,omitempty" description:"Absent for a start that was refused."`
	BacklogTaskID BacklogTaskID `json:"backlogTaskId,omitempty"`
	// StartedBySessionID names the worker that started this one.
	StartedBySessionID SessionID          `json:"startedBySessionId,omitempty" description:"The worker that started it; absent when the goal's session did."`
	Name               string             `json:"name"`
	Agent              string             `json:"agent,omitempty"`
	Reused             bool               `json:"reused,omitempty" description:"It existed before the goal, so it has no state, files or token totals."`
	State              SwarmWorkerState   `json:"state,omitempty" enum:"working,finished,failed,stopped"`
	Reason             string             `json:"reason,omitempty" description:"Free text an agent or the start reported."`
	ReasonCode         SwarmReasonCode    `json:"reasonCode,omitempty" enum:"session_deleted,never_started" description:"A reason the service gives itself. Allow for codes added later."`
	Files              []string           `json:"files,omitempty" description:"Names of the files it registered."`
	PullRequests       []SwarmPullRequest `json:"pullRequests,omitempty"`
	Usage              *SwarmUsage        `json:"usage,omitempty" description:"Absent when its agent reports no usage."`
	StartedAt          *time.Time         `json:"startedAt,omitempty" description:"When its session was created. Absent for a reused worker, a refused start, a session deleted before it was read, and records that ended before this was recorded."`
	EndedAt            *time.Time         `json:"endedAt,omitempty" description:"When its last turn ended. Absent for a worker still working, a reused worker and a terminal worker, whenever no turn end was recorded, and on records that ended before this was recorded."`
}

// SwarmPullRequest is one pull request a worker opened.
type SwarmPullRequest struct {
	URL    string `json:"url"`
	Number int    `json:"number,omitempty"`
	Title  string `json:"title,omitempty"`
}

// SwarmUsage is one worker's token total.
type SwarmUsage struct {
	InputTokens       *int64               `json:"inputTokens,omitempty"`
	CachedInputTokens *int64               `json:"cachedInputTokens,omitempty"`
	OutputTokens      *int64               `json:"outputTokens,omitempty"`
	Model             string               `json:"model,omitempty"`
	CostUSD           *float64             `json:"costUsd,omitempty"`
	Exact             bool                 `json:"exact" description:"False when the total may cover other work or misses some."`
	InexactReasons    []SwarmInexactReason `json:"inexactReasons,omitempty" description:"Why the total is not exact. Allow for codes added later."`
}

// Where a person asked for a goal, when not from a chat.
const (
	SwarmFromNewTask = "new_task"
	SwarmFromCommand = "command"
)

// SwarmActive selects, in a filter only, the open swarms and those with a worker
// still working.
const SwarmActive SwarmState = "active"

// SwarmFilter selects swarms; an empty field selects all.
type SwarmFilter struct {
	ID              string
	ProjectID       ProjectID
	SessionID       SessionID
	ClientMessageID string
	State           SwarmState
	// Query is plain text matched against the values a swarm shows.
	Query string
	// WorkerSessionID selects the swarm that started that worker.
	WorkerSessionID SessionID
	// After skips to what follows this place in the list.
	After *SwarmPosition
	Limit int64
}

// SwarmPosition is a place in the list, which runs newest first.
type SwarmPosition struct {
	RequestedAt time.Time
	ID          string
}

// SwarmPage is one page of a swarm list.
type SwarmPage struct {
	Swarms     []Swarm
	NextCursor string
	// Total counts every match, whatever the page.
	Total int64
}

// SwarmTurn is what a swarm reads from one conversation turn.
type SwarmTurn struct {
	SessionID   SessionID
	State       TurnState
	RequestedAt time.Time
	StartedAt   *time.Time
	CompletedAt *time.Time
	StoppedAt   *time.Time
	StoppedBy   SessionID
	// Steered reports a message that went into a turn already running, in a batch.
	Steered bool
}

// SwarmSend is one message a session put into another session's chat.
type SwarmSend struct {
	SessionID SessionID
	Sender    SessionID
	At        time.Time
	Opening   bool
}

type workerReadKey struct{}

// WithWorkerRead marks a task read as the way a goal reads one of its own workers.
func WithWorkerRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, workerReadKey{}, true)
}

// IsWorkerRead reports whether WithWorkerRead marked ctx.
func IsWorkerRead(ctx context.Context) bool {
	marked, _ := ctx.Value(workerReadKey{}).(bool)
	return marked
}
