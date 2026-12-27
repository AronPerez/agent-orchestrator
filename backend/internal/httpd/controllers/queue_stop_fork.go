package controllers

import (
	"context"
	"net/http"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// stopContext marks a Stop as a person's, unless a session or an agent token asks for it.
func stopContext(r *http.Request) context.Context {
	switch access.CallerFrom(r.Context()).Kind {
	case access.CallerSession, access.CallerToken:
		return r.Context()
	default:
		return ports.WithQueueStop(r.Context(), domain.QueueStoppedByPerson)
	}
}
