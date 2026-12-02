package daemon

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/aoagents/agent-orchestrator/backend/internal/cdc"
	decisionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/decision"
)

// startEndedSessionSweeper closes decision calls whose session has ended: once
// at start, for calls left from before, and again each time a session is
// marked terminated. The returned function unsubscribes it from the feed.
func startEndedSessionSweeper(ctx context.Context, broadcaster *cdc.Broadcaster, service *decisionsvc.Service, log *slog.Logger) (<-chan struct{}, func()) {
	sweeper := decisionsvc.NewEndedSessionSweeper(service, log)
	unsubscribe := broadcaster.Subscribe(wakeOnSessionEnded(sweeper.Wake))
	return sweeper.Start(ctx), unsubscribe
}

// wakeOnSessionEnded calls wake for each session update that says the session
// is terminated. It never blocks the feed.
func wakeOnSessionEnded(wake func()) func(cdc.Event) {
	return func(e cdc.Event) {
		if e.Type != cdc.EventSessionUpdated {
			return
		}
		var payload struct {
			IsTerminated bool `json:"isTerminated"`
		}
		if json.Unmarshal(e.Payload, &payload) != nil || !payload.IsTerminated {
			return
		}
		wake()
	}
}
