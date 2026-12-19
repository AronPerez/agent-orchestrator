package domain

// DecisionWaitProtocol is the optional history-aware exchange version.
const DecisionWaitProtocol = 2

// DecisionWaitState acknowledges only verified history for waiting exchanges.
type DecisionWaitState struct {
	Epoch    string                            `json:"epoch"`
	Revision int64                             `json:"revision"`
	After    map[string]DecisionWaitCheckpoint `json:"after,omitempty"`
}

// DecisionWaitCheckpoint identifies a verified contiguous wait-only prefix.
type DecisionWaitCheckpoint struct {
	Base int64  `json:"base"`
	Seq  int64  `json:"seq"`
	ID   string `json:"id"`
}

// DecisionWaitSnapshot is one coherent view of history and its invalidation signal.
type DecisionWaitSnapshot struct {
	State       DecisionWaitState
	Heads       DecisionHeads
	Entries     []DecisionEntry
	More        bool
	Reset       bool
	Available   bool
	Invalidated <-chan struct{}
}
