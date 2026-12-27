package ports

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

type queueStopKey struct{}

// WithQueueStop says why a Chat interrupt made under ctx cancels the queue.
func WithQueueStop(ctx context.Context, by domain.QueueStop) context.Context {
	return context.WithValue(ctx, queueStopKey{}, by)
}

// QueueStopFromContext returns the reason set by WithQueueStop, or
// domain.QueueStoppedBySession.
func QueueStopFromContext(ctx context.Context) domain.QueueStop {
	by, _ := ctx.Value(queueStopKey{}).(domain.QueueStop)
	return by
}
