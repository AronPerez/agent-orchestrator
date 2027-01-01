package persistenthost

import (
	"slices"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
)

// KilledWithAgent reports whether sessionID's host was killed on this boot and
// the agent it ran is proven gone too: nothing of the chat runs, yet another
// start stays refused until the computer restarts. It only reads. A record
// without the agent's process or start, or one that cannot be read, is no proof.
func KilledWithAgent(dataDir, sessionID string) bool {
	d, err := readDescriptor(dataDir, sessionID)
	if err != nil || !processalive.Exited(d.PID) {
		return false
	}
	boot, _, _ := strings.Cut(d.ProviderStart, " ")
	current, err := currentBootIdentity()
	if err != nil || priorBootIdentity(boot, current) {
		return false
	}
	if gone, _ := providerGroupGone(d.ProviderPID, d.ProviderStart); !gone {
		return false
	}
	probe := probeUnpublishedHostWith(dataDir, sessionID, probeLaunchForCleanup)
	if probe == nil {
		// A shared host's session has no launch record of its own.
		return killedHostBlock(dataDir, sessionID, d.PID) != nil
	}
	pids, only := onlyExited(probe, false)
	return only && !slices.ContainsFunc(pids, func(pid int) bool { return pid != d.PID })
}
