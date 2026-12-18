package runtimeselect

import "github.com/aoagents/agent-orchestrator/backend/internal/ports"

// CanRestartInPlace refuses direct hosts whose restart destroys their supervisor.
func (r *hybridRuntime) CanRestartInPlace(handle ports.RuntimeHandle) bool {
	backend, _ := r.route(handle)
	_, ok := backend.(ports.RuntimeRestarter)
	return backend == r.legacy && ok
}
