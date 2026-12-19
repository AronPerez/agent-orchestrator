package controllers

import (
	"context"
	"net/http"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync"
)

// DecisionSyncWaitState is disposable metadata for a negotiated waiting exchange.
type DecisionSyncWaitState struct {
	Epoch    string                                `json:"epoch"`
	Revision int64                                 `json:"revision"`
	After    map[string]DecisionSyncWaitCheckpoint `json:"after,omitempty"`
}

// DecisionSyncWaitCheckpoint names the base and tail of verified wait-only history.
type DecisionSyncWaitCheckpoint struct {
	Base int64  `json:"base"`
	Seq  int64  `json:"seq"`
	ID   string `json:"id"`
}

func waitStateFromDTO(state *DecisionSyncWaitState) *domain.DecisionWaitState {
	if state == nil {
		return nil
	}
	out := &domain.DecisionWaitState{Epoch: state.Epoch, Revision: state.Revision, After: map[string]domain.DecisionWaitCheckpoint{}}
	for origin, point := range state.After {
		out.After[origin] = domain.DecisionWaitCheckpoint{Base: point.Base, Seq: point.Seq, ID: point.ID}
	}
	return out
}

func waitStateToDTO(state *domain.DecisionWaitState) *DecisionSyncWaitState {
	if state == nil {
		return nil
	}
	out := &DecisionSyncWaitState{Epoch: state.Epoch, Revision: state.Revision}
	if len(state.After) > 0 {
		out.After = map[string]DecisionSyncWaitCheckpoint{}
		for origin, point := range state.After {
			out.After[origin] = DecisionSyncWaitCheckpoint{Base: point.Base, Seq: point.Seq, ID: point.ID}
		}
	}
	return out
}

func writeDecisionWaitError(w http.ResponseWriter, r *http.Request, err error) bool {
	var status int
	var code, message string
	switch {
	case errors.Is(err, decisionsync.ErrWaitHistoryReset):
		status, code, message = http.StatusConflict, "DECISION_SYNC_WAIT_RESET", "The waiting history changed; retry from actual stored history."
	case errors.Is(err, decisionsync.ErrWaitStateInvalid):
		status, code, message = http.StatusBadRequest, "DECISION_SYNC_WAIT_INVALID", "The waiting acknowledgement is invalid or exceeds its bounds."
	case errors.Is(err, decisionsync.ErrWaitUnavailable):
		status, code, message = http.StatusServiceUnavailable, "DECISION_SYNC_WAIT_UNAVAILABLE", "History-aware waiting is unavailable."
	default:
		return false
	}
	envelope.WriteAPIError(w, r, status, "decision_sync", code, message, nil)
	return true
}

func (c *DecisionSyncController) validateDecisionWaitResponse(ctx context.Context, state *domain.DecisionWaitState) error {
	if validator, ok := c.Svc.(interface {
		ValidateDecisionWait(context.Context, *domain.DecisionWaitState) error
	}); ok {
		return validator.ValidateDecisionWait(ctx, state)
	}
	return decisionsync.ErrWaitUnavailable
}
