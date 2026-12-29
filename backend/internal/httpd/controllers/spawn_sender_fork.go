package controllers

import (
	"net/http"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// remoteSender is the session on another computer that a start call says wrote
// its prompt. An access token names itself in the prompt, so it names no other
// sender, and a computer without a name is not shown. hostID is this computer:
// a call that claims to come from it is not believed, as the chat would show one
// of its own sessions as the author.
func remoteSender(r *http.Request, hostID string, in SpawnSessionRequest) ports.RemoteSender {
	if access.CallerFrom(r.Context()).Kind == access.CallerToken {
		return ports.RemoteSender{}
	}
	if in.SenderHost != nil && hostID != "" && strings.TrimSpace(domain.SanitizeControlChars(in.SenderHost.HostID)) == hostID {
		return ports.RemoteSender{}
	}
	name := senderName(r, in.SenderName, string(in.SenderSessionID))
	if name == "" {
		return ports.RemoteSender{}
	}
	return ports.RemoteSender{Name: name, Host: senderHost(r, in.SenderHost, string(in.SenderSessionID))}
}
