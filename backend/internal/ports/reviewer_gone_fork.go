package ports

import "github.com/aoagents/agent-orchestrator/backend/internal/errors"

// ErrReviewerNotProvenGone is a stop after which the reviewer's agent may still work.
// Its turn stays open, and the service looks for the reviewer until it is gone.
var ErrReviewerNotProvenGone = errors.New("the reviewer's agent is not proven gone")
