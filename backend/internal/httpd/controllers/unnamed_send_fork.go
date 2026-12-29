package controllers

import (
	"context"
	"net/http"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// unnamedSend marks a send that says nothing about who wrote it, unless a session
// or an agent token makes it.
func unnamedSend(r *http.Request) context.Context {
	switch access.CallerFrom(r.Context()).Kind {
	case access.CallerSession, access.CallerToken:
		return r.Context()
	default:
		return ports.WithUnnamedSend(r.Context())
	}
}
