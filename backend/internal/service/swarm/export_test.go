package swarm

import "time"

// SetCopyLimit shortens how long a delete waits for its copy.
func SetCopyLimit(s *Service, limit time.Duration) { s.copyLimit = limit }

// FailureLine is what a failed swarm's notice says about why.
var FailureLine = failureLine

// These let a test step the service's clock as Run does.
const (
	SweepInterval = sweepInterval
	EndConfirm    = endConfirm
)
