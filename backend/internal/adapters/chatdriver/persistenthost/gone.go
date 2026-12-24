package persistenthost

import (
	"os"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
)

// Gone reports whether sessionID's chat host and its agent are proven gone, the
// proof ConnectOrStart needs before it starts another, without dialing a host.
// A host that runs, hangs or was killed with its agent unaccounted for is not.
func Gone(dataDir, sessionID string) bool {
	if retirePriorBootHostOwnership(dataDir, sessionID) != nil {
		return false
	}
	d, err := readDescriptor(dataDir, sessionID)
	if errors.Is(err, os.ErrNotExist) {
		return probeUnpublishedHost(dataDir, sessionID) == nil
	}
	if err != nil || !processalive.Exited(d.PID) {
		return false
	}
	return probeUnpublishedHost(dataDir, sessionID) == nil && killedHostBlock(dataDir, sessionID, d.PID) == nil
}
