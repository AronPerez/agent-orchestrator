package swarm

import "time"

// SetCopyLimit shortens how long a delete waits for its copy.
func SetCopyLimit(s *Service, limit time.Duration) { s.copyLimit = limit }

// These let a test step the service's clock as Run does.
const (
	SweepInterval = sweepInterval
	EndConfirm    = endConfirm
)
