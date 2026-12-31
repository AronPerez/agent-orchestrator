//go:build !windows

package conpty

import (
	"os"

	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
)

// pidAlive reports whether the host still runs. One that exited counts as gone
// even when nothing collects it, as in a container without an init process.
func pidAlive(pid int) bool {
	return processalive.Alive(pid)
}

// defaultOSProcessFinder wraps os.FindProcess for Unix (always succeeds on
// Unix; the returned handle is valid for Kill).
func defaultOSProcessFinder(pid int) (processKiller, error) {
	return os.FindProcess(pid)
}
