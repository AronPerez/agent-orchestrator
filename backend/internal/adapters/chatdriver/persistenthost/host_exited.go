package persistenthost

import (
	"slices"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// hostExitedError: the host is proven gone; agentGone, which only a stop sets, that its agent is too.
type hostExitedError struct {
	pid       int
	agentGone bool
	err       error
}

func (e *hostExitedError) Error() string { return e.err.Error() }
func (e *hostExitedError) Unwrap() error { return e.err }

// OnlyHostExited reports whether only killed hosts with gone agents failed in err, and a host pid.
func OnlyHostExited(err error) (int, bool) {
	pids, only := onlyExited(err, true)
	if !only {
		return 0, false
	}
	return pids[0], true
}

// RestartRequiredError is an admitted host, shared or not, that exited on this
// boot without proving its cleanup. Its block lasts until the computer restarts.
type RestartRequiredError struct{ Err error }

func (e *RestartRequiredError) Error() string { return e.Err.Error() }
func (e *RestartRequiredError) Unwrap() error { return e.Err }

// OnlyRestartRequired reports whether every failure in err, not just one, is a RestartRequiredError.
func OnlyRestartRequired(err error) bool {
	switch e := err.(type) { //nolint:errorlint // Every branch of the tree must qualify.
	case *RestartRequiredError:
		return true
	case interface{ Unwrap() error }:
		return OnlyRestartRequired(e.Unwrap())
	case interface{ Unwrap() []error }:
		found := false
		for _, cause := range e.Unwrap() {
			// The port's sentinel labels the failure beside it.
			if cause == ports.ErrChatRecoveryInconclusive { //nolint:errorlint // The bare label only.
				continue
			}
			if !OnlyRestartRequired(cause) {
				return false
			}
			found = true
		}
		return found
	}
	return false
}

// onlyExited returns the host pids when every failure in err, not just one, is an exited host.
func onlyExited(err error, agentGone bool) ([]int, bool) {
	if e, ok := err.(*hostExitedError); ok && (e.agentGone || !agentGone) { //nolint:errorlint // Walks the tree.
		return []int{e.pid}, true
	}
	switch e := err.(type) { //nolint:errorlint // Every branch of the tree must qualify.
	case interface{ Unwrap() error }:
		return onlyExited(e.Unwrap(), agentGone)
	case interface{ Unwrap() []error }:
		var pids []int
		for _, cause := range e.Unwrap() {
			more, only := onlyExited(cause, agentGone)
			if !only {
				return nil, false
			}
			pids = append(pids, more...)
		}
		return pids, len(pids) > 0
	}
	return nil, false
}

// providerStartRecord is "<boot> <leader start>", or "" when either cannot be read.
// A host records its own the same way.
func providerStartRecord(pid int) string {
	boot, err := currentBootIdentity()
	start := processStartTime(pid)
	if err != nil || start == "" {
		return ""
	}
	return boot + " " + start
}

// endOrphanedProvider does the killed host d's normal stop for it; only the stop path calls it.
func endOrphanedProvider(d Descriptor, probe error) error {
	if probe == nil {
		// A shared host's session has no launch record of its own.
		if d.ProviderPID == 0 {
			return nil
		}
		if err := leaveAgentGroup(d.ProviderPID, d.ProviderStart); err != nil {
			return err
		}
		if !endProviderGroup(d.ProviderPID, d.ProviderStart) {
			return errors.Errorf("%w: chat host %d exited and its agent is not proven gone", ErrOwnershipInconclusive, d.PID)
		}
		return nil
	}
	pids, only := onlyExited(probe, false)
	if !only || slices.ContainsFunc(pids, func(pid int) bool { return pid != d.PID }) {
		return probe
	}
	if err := leaveAgentGroup(d.ProviderPID, d.ProviderStart); err != nil {
		return errors.Join(probe, err)
	}
	if !endProviderGroup(d.ProviderPID, d.ProviderStart) {
		return probe
	}
	// Still a failure, so that a resume stays refused.
	return &hostExitedError{pid: d.PID, agentGone: true, err: probe}
}
