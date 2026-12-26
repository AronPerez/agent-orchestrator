package ports

import "time"

// ChatTurnlessWorkAdopter is implemented by a conversation that ends an agent's
// work outside any turn by itself: once the agent stays quiet, or once it says
// that it stopped. What that end completes does not outlive a daemon, so after a
// live reconnect the chat service hands the work back. Call it before
// ActivateLiveReconnect, which may replay how the work went on.
type ChatTurnlessWorkAdopter interface {
	AdoptTurnlessWork(work ChatTurnlessWork)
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
}

// ChatRunningItem is a command or tool with no recorded end.
type ChatRunningItem struct {
	ProviderItemID string
	StartedAt      time.Time
}

// ChatOpenMessage is a message with no recorded end, and its text so far.
type ChatOpenMessage struct {
	ProviderItemID string
	Text           string
}
