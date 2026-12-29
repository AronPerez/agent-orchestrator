package controllers

import (
	"net/http"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// remoteSender is the session on another computer that a start call says wrote
// its prompt. An access token names itself in the prompt, so it names no other
// sender, and a computer without a name is not shown.
func remoteSender(r *http.Request, in SpawnSessionRequest) ports.RemoteSender {
	if access.CallerFrom(r.Context()).Kind == access.CallerToken {
		return ports.RemoteSender{}
	}
	name := senderName(r, in.SenderName, string(in.SenderSessionID))
	if name == "" {
		return ports.RemoteSender{}
	}
	return ports.RemoteSender{Name: name, Host: senderHost(r, in.SenderHost, string(in.SenderSessionID))}
}
