package persistenthost

import "github.com/aoagents/agent-orchestrator/backend/internal/errors"

// leaveAgentGroup moves this service out of the agent's process group, if it is
// in it: a stop signals that whole group. A service started from the agent's
// shell is in it. Call it before anything that ends the group; on an error,
// send and signal nothing.
func leaveAgentGroup(agent int) error {
	// No agent recorded, or a number that is never one.
	if agent <= 1 || ownProcessGroup() != agent {
		return nil
	}
	if err := leaveProcessGroup(); err != nil {
		return errors.Errorf("%w: this service could not leave the agent's process group %d: %w", ErrOwnershipInconclusive, agent, err)
	}
	if ownProcessGroup() == agent {
		return errors.Errorf("%w: this service is still in the agent's process group %d", ErrOwnershipInconclusive, agent)
	}
	return nil
}
