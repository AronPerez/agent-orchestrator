package mcpserver

import (
	"context"
	"net/http"
	"slices"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// requireSpawnManager refuses to name a manager to a daemon that would ignore
// it and start the worker without one.
func requireSpawnManager(ctx context.Context, s *server) error {
	var response struct {
		Capabilities []string `json:"capabilities"`
	}
	err := s.daemon.GetJSON(ctx, "coordination/capabilities", &response)
	var refused daemonStatusError
	if err != nil && (!errors.As(err, &refused) || refused.status != http.StatusNotFound) {
		return err
	}
	if !slices.Contains(response.Capabilities, "spawn-manager") {
		return errors.New("the Orchestrator service is too old for managerSessionId, so nothing was started. Ask the user to update it, or leave out managerSessionId")
	}
	return nil
}
