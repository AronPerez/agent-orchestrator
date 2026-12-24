package persistenthost

import (
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// leaveAgentGroup moves this service out of the agent's process group, if it is
// in it: a stop signals that whole group. A service started from the agent's
// shell is in it. Call it before anything that ends the group; on an error,
// send and signal nothing.
func leaveAgentGroup(agent int, record string) error {
	// No agent recorded, or a number that is never one.
	if agent <= 1 || !inAgentGroup(agent, record) {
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

// inAgentGroup reports whether this service is in the process group of the
// agent recorded as agent and record. The number alone can name a later group:
// it is reused once the agent's group is empty. As in endProviderGroup, a record
// from an earlier boot or a leader with another start shows that it has been.
// Where neither can be read, the number is all there is.
func inAgentGroup(agent int, record string) bool {
	if ownProcessGroup() != agent {
		return false
	}
	boot, start, ok := strings.Cut(record, " ")
	current, err := currentBootIdentity()
	if !ok || err != nil {
		return true
	}
	leader := processStartTime(agent)
	return !priorBootIdentity(boot, current) && (leader == "" || leader == start)
}
