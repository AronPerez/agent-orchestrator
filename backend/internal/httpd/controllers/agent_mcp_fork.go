package controllers

import (
	"net/http"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/agentmcp"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/connectors"
)

// The fork's connector rules for a caller on another machine (connectors.go)
// also hold for an agent's own tool servers.

func isRemoteTarget(target string) bool {
	return strings.HasPrefix(target, "https://") || strings.HasPrefix(target, "http://")
}

// redactAgentMCPServers hides command arguments and key-like parts of an
// address from a caller on another machine.
func redactAgentMCPServers(r *http.Request, servers []agentmcp.Server) []agentmcp.Server {
	if !requestscope.IsLAN(r.Context()) {
		return servers
	}
	out := make([]agentmcp.Server, len(servers))
	for i, server := range servers {
		if isRemoteTarget(server.Target) {
			masked := connectors.MaskedRemoteURL(server.Target)
			server.Detail = connectors.HideInText(strings.ReplaceAll(server.Detail, server.Target, masked), server.Target)
			server.Target = masked
		} else if command, args, ok := strings.Cut(server.Target, " "); ok && args != "" {
			server.Target = command + " …"
		}
		out[i] = server
	}
	return out
}

// rejectLANAgentMCPTarget refuses a server that runs a command or lives on this
// machine when another machine asks to add it.
func rejectLANAgentMCPTarget(w http.ResponseWriter, r *http.Request, target string) bool {
	if !requestscope.IsLAN(r.Context()) {
		return false
	}
	target = strings.TrimSpace(target)
	switch {
	case !isRemoteTarget(target):
		envelope.WriteAPIError(w, r, http.StatusForbidden, "forbidden", "CONNECTOR_COMMAND_LOOPBACK_REQUIRED", "A connector that runs a command must be set up on the machine that runs it", nil)
	case connectors.LoopbackURL(target):
		envelope.WriteAPIError(w, r, http.StatusForbidden, "forbidden", "CONNECTOR_LOOPBACK_REQUIRED", "A connector for a server on the machine itself must be set up on that machine", nil)
	default:
		return false
	}
	return true
}
