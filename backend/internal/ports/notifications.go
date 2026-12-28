package ports

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// NotificationIntent is the lifecycle-to-notification-producer contract. It is
// not an HTTP DTO; lifecycle fills it from facts it already has after the
// underlying session/PR state write succeeds.
type NotificationIntent struct {
	Type      domain.NotificationType
	SessionID domain.SessionID
	ProjectID domain.ProjectID
	PRURL     string
	CreatedAt time.Time
	// SourceKey makes one terminal fact idempotent across retries and restarts.
	SourceKey string

	// Enrichment hints. These avoid storage reads on the hot path.
	SessionDisplayName string
	// TurnFailure is the fixed summary of a failed Chat turn behind a
	// needs_input notification. Empty for every other pause.
	TurnFailure    string
	PRNumber       int
	PRTitle        string
	PRSourceBranch string
	PRTargetBranch string
	Provider       string
	Repo           string

	// Decision identity and recorded labels for decision_needed. The labels
	// come from the call's immutable raised entry, so a remote call needs no
	// local session or project lookup. Context, options, and notes are never
	// part of this contract: only the title may reach a lock screen.
	DecisionCallID       string
	DecisionOriginHostID string
	DecisionProjectName  string
	DecisionStreamName   string
	DecisionTitle        string

	// SwarmID and SwarmState are a swarm_ended's swarm and how it ended. Title is
	// then its goal and Body the one line that says most about the ending.
	SwarmID    string
	SwarmState domain.SwarmState

	// InitiallyRead stores a new row as already read and announces nothing:
	// no live "created" event, so no OS toast and no unread badge. It is for
	// decisions this machine learns of by sync long after they were raised.
	InitiallyRead bool

	// Title and Body are an orchestrator_message's text, written by Orchestrator from the orchestrator's message.
	// Body is also the question a needs_input asks, when it is known.
	Title string
	Body  string

	ChatRequestID string
	BotOnly       bool
}

// OrchestratorQuestion is the notification that a V2 orchestrator, called name, needs the user.
func OrchestratorQuestion(session domain.SessionID, project domain.ProjectID, name, said, sourceKey string) NotificationIntent {
	return NotificationIntent{
		Type: domain.NotificationOrchestratorMessage, SessionID: session, ProjectID: project, SourceKey: sourceKey,
		Title: name + " needs your input", Body: domain.NotificationLine(said),
	}
}

// NotificationResolution is the lifecycle-to-notification-producer contract for
// closing notifications whose underlying issue went away. Lifecycle fills it
// after the durable fact that resolves the issue is written — the session left
// the needs-input family, the PR stopped waiting on a merge.
//
// DecisionCallID targets one decision call and is exclusive: it cannot be
// combined with a session or PR. Otherwise PRURL wins when set (a PR-scoped
// notification can outlive its session's activity churn), and the resolution
// is scoped to SessionID.
type NotificationResolution struct {
	Type           domain.NotificationType
	SessionID      domain.SessionID
	PRURL          string
	DecisionCallID string
	ResolvedAt     time.Time
}

// AgentEvents hears session transitions that only the notification webhook
// sends. Implementations must not block.
type AgentEvents interface {
	TurnEnded(rec domain.SessionRecord, failed bool)
	SessionStopped(rec domain.SessionRecord)
	SessionDied(rec domain.SessionRecord)
}

type stopReportKey struct{}

// WithStopReport marks ctx as a stop the user asked for, so the termination it
// applies is sent to AgentEvents.
func WithStopReport(ctx context.Context) context.Context {
	return context.WithValue(ctx, stopReportKey{}, true)
}

// StopReported reports whether WithStopReport marked ctx.
func StopReported(ctx context.Context) bool {
	marked, _ := ctx.Value(stopReportKey{}).(bool)
	return marked
}
