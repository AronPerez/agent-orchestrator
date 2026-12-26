package ports

// ChatTurnlessWorkAdopter is implemented by a conversation that ends an agent's
// work outside any turn by itself, once the agent stays quiet. That wait does not
// outlive a daemon, so after a live reconnect the chat service hands the work
// back. runningItems are the provider item ids of the commands and tools the
// work still has running; it cannot end before they do. Call it before
// ActivateLiveReconnect, which may replay how the work went on.
type ChatTurnlessWorkAdopter interface {
	AdoptTurnlessWork(runningItems []string)
}
