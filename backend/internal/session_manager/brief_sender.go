package sessionmanager

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// withBriefSender names the calling session as the author of a new worker's
// opening brief, or the session on another computer that the start call names.
// A person (the app, or a shell outside a session) is no caller.
// A session that runs an automation, moves or forks a worker did not write its
// brief.
func withBriefSender(ctx context.Context, cfg ports.SpawnConfig) context.Context {
	from := domain.SessionID(caller.From(ctx))
	if cfg.Kind != domain.KindWorker || cfg.AutomationRunID != nil || cfg.MovedHere || cfg.Transfer != nil || cfg.Fork != nil {
		return ctx
	}
	if from == "" {
		return ports.WithRemoteBriefSender(ctx, ports.RemoteSender{Name: cfg.SenderName, Host: cfg.SenderHost})
	}
	return ports.WithBriefSender(ctx, from)
}
