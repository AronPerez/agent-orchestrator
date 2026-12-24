package ports

// ChatLiveTurnReporter is implemented by a conversation whose provider process
// can say, after a live reconnect, that the agent is in a turn AO may hold no
// record of.
type ChatLiveTurnReporter interface {
	LiveTurnActive() bool
}
