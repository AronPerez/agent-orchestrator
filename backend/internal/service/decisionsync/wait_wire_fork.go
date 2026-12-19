package decisionsync

import "github.com/aoagents/agent-orchestrator/backend/internal/domain"

// WireWaitState is the negotiated exchange-only history acknowledgement.
type WireWaitState struct {
	Epoch    string                        `json:"epoch"`
	Revision int64                         `json:"revision"`
	After    map[string]WireWaitCheckpoint `json:"after,omitempty"`
}

// WireWaitCheckpoint bounds a contiguous prefix by its actual base and tail.
type WireWaitCheckpoint struct {
	Base int64  `json:"base"`
	Seq  int64  `json:"seq"`
	ID   string `json:"id"`
}

func waitStateToWire(state *domain.DecisionWaitState) *WireWaitState {
	if state == nil {
		return nil
	}
	out := &WireWaitState{Epoch: state.Epoch, Revision: state.Revision}
	if len(state.After) > 0 {
		out.After = map[string]WireWaitCheckpoint{}
		for origin, point := range state.After {
			out.After[origin] = WireWaitCheckpoint{Base: point.Base, Seq: point.Seq, ID: point.ID}
		}
	}
	return out
}

func waitStateFromWire(state *WireWaitState) *domain.DecisionWaitState {
	if state == nil {
		return nil
	}
	out := &domain.DecisionWaitState{Epoch: state.Epoch, Revision: state.Revision}
	if len(state.After) > 0 {
		out.After = map[string]domain.DecisionWaitCheckpoint{}
		for origin, point := range state.After {
			out.After[origin] = domain.DecisionWaitCheckpoint{Base: point.Base, Seq: point.Seq, ID: point.ID}
		}
	}
	return out
}
