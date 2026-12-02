package daemon

import (
	"encoding/json"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/cdc"
)

func TestWakeOnSessionEndedWakesForATerminatedSessionOrADecisionChange(t *testing.T) {
	wakes := 0
	handle := wakeOnSessionEnded(func() { wakes++ })
	for _, tc := range []struct {
		name    string
		event   cdc.Event
		wantNew int
	}{
		{"terminated", cdc.Event{Type: cdc.EventSessionUpdated, Payload: json.RawMessage(`{"isTerminated":true,"activity":"exited"}`)}, 1},
		{"idle", cdc.Event{Type: cdc.EventSessionUpdated, Payload: json.RawMessage(`{"isTerminated":false,"activity":"idle"}`)}, 0},
		{"created", cdc.Event{Type: cdc.EventSessionCreated, Payload: json.RawMessage(`{"isTerminated":true}`)}, 0},
		// A delivery recorded after its session's own event gets another pass this way.
		{"decision", cdc.Event{Type: cdc.EventDecisionUpdated, Payload: json.RawMessage(`{"callId":"dec_1"}`)}, 1},
		{"unreadable", cdc.Event{Type: cdc.EventSessionUpdated, Payload: json.RawMessage(`{`)}, 0},
	} {
		before := wakes
		handle(tc.event)
		if got := wakes - before; got != tc.wantNew {
			t.Errorf("%s: woke %d times; want %d", tc.name, got, tc.wantNew)
		}
	}
}
