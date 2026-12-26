package ports

import "time"

// ChatTurnlessWorkAdopter is implemented by a conversation that ends an agent's
// work outside any turn by itself, once the agent stays quiet. That wait does not
// outlive a daemon, so after a live reconnect the chat service hands the work
// back. running is the commands and tools with no recorded end; the work cannot
// end before they do. Those from before the agent's process started are ignored:
// an earlier process left them. Call it before ActivateLiveReconnect, which may
// replay how the work went on.
type ChatTurnlessWorkAdopter interface {
	AdoptTurnlessWork(running []ChatRunningItem)
}

// ChatRunningItem is a command or tool with no recorded end.
type ChatRunningItem struct {
	ProviderItemID string
	StartedAt      time.Time
}
