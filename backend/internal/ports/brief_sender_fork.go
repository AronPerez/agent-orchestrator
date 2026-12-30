package ports

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// RemoteSender is a session on another computer as it named itself: attribution
// only, never looked up here.
type RemoteSender struct {
	Name string
	Host domain.SenderHost
}

type remoteBriefSenderKey struct{}

// WithRemoteBriefSender names the session on another computer that started the
// worker whose opening prompt is delivered under ctx.
func WithRemoteBriefSender(ctx context.Context, sender RemoteSender) context.Context {
	return context.WithValue(ctx, remoteBriefSenderKey{}, sender)
}

// RemoteBriefSender returns the sender set by WithRemoteBriefSender, if any.
func RemoteBriefSender(ctx context.Context) RemoteSender {
	sender, _ := ctx.Value(remoteBriefSenderKey{}).(RemoteSender)
	return sender
}
