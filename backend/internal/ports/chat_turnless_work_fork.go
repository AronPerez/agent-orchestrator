package ports

import "time"

// ChatTurnlessWorkAdopter is implemented by a conversation that ends an agent's
// work outside any turn by itself: once the agent stays quiet, or once it says
// that it stopped. What that end completes does not outlive a daemon, so after a
// live reconnect the chat service hands the work back. Call it before
// ActivateLiveReconnect, which may replay how the work went on. The service also
// calls it, with no work, when an answered request lets the agent go on.
type ChatTurnlessWorkAdopter interface {
	AdoptTurnlessWork(work ChatTurnlessWork)
}

// ChatAgentStartReporter is implemented by a conversation that can tell when its
// agent's process started. An earlier process left the work from before that.
type ChatAgentStartReporter interface {
	// AgentStartedAt is zero for an agent that no host keeps alive.
	AgentStartedAt() time.Time
}

// ChatTurnlessWork is what an agent's work outside any turn left without an end.
type ChatTurnlessWork struct {
	// Running is the commands and tools with no recorded end; the work cannot end
	// before they do. Those from before the agent's process started are ignored:
	// an earlier process left them.
	Running []ChatRunningItem
	// Messages is the messages the agent may still be writing. They end with the
	// work.
	Messages []ChatOpenMessage
	// Reasoning is the reasoning the agent may still be writing, by provider item
	// id. It ends like the messages, with its text as stored.
	Reasoning []string
	// KeepState is set for a chat that does not read as working. Unless the agent
	// goes on, the end of this work must not change what the chat reads as.
	KeepState bool
	// Over is set when the record shows that the agent ended this work, so that
	// quiet is enough to end it also for an agent that reports its own state.
	// Running is empty then.
	Over bool
}

// ChatRunningItem is a command or tool with no recorded end.
type ChatRunningItem struct {
	ProviderItemID string
	StartedAt      time.Time
	// Unreported is a tool the user allowed and the agent has not mentioned since.
	Unreported bool
}

// Rejects reports a decision that keeps the tool from running.
func (k ChatDecisionKind) Rejects() bool {
	return k == ChatDecisionRejectOnce || k == ChatDecisionRejectAlways
}

// ChatOpenMessage is a message with no recorded end, and its text so far.
type ChatOpenMessage struct {
	ProviderItemID string
	Text           string
}
