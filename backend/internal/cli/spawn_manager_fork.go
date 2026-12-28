package cli

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const coordinationCapabilitySpawnManager = "spawn-manager"

// checkManagerFlag refuses a --manager that no start could honor.
func checkManagerFlag(opts spawnOptions) error {
	if strings.TrimSpace(opts.manager) == "" {
		return usageError{fmt.Errorf("--manager needs a session id")}
	}
	if opts.kind == "orchestrator" {
		return usageError{fmt.Errorf("--manager is supported for worker sessions only")}
	}
	return nil
}

// requireSpawnManager refuses to name a manager to a daemon that would ignore
// it and start the worker without one. otherHost says that caller is a session
// of another computer than the one that starts the worker.
func (c *commandContext) requireSpawnManager(ctx context.Context, manager, caller string, otherHost bool) error {
	if otherHost && manager == caller {
		return usageError{fmt.Errorf("session %s is on this computer. Name a manager on the computer that starts the worker", manager)}
	}
	var response coordinationCapabilitiesResponse
	err := c.getJSON(ctx, "coordination/capabilities", &response)
	var refused apiResponseError
	if err != nil && (!errors.As(err, &refused) || refused.StatusCode != http.StatusNotFound) {
		return err
	}
	if slices.Contains(response.Capabilities, coordinationCapabilitySpawnManager) {
		return nil
	}
	return fmt.Errorf("the Orchestrator service%s is too old for --manager, so nothing was started. Update it, or leave out --manager", c.resolvedBySuffix())
}
