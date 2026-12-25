package chat_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// Task status follows a queued goal that was sent now by this: the turn that
// took it carries a steer note naming the goal's own turn.
func TestTheSendNowNoteNamesTheQueuedTurnItTook(t *testing.T) {
	h, _ := steerHarness(t)
	ctx := context.Background()
	queued, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "a goal", ClientMessageID: "queued-1", Origin: domain.MessageOriginHuman})
	if err != nil {
		t.Fatalf("queue: %v", err)
	}
	if _, err := h.svc.PromoteQueuedTurn(ctx, testSession, queued.ID); err != nil {
		t.Fatalf("PromoteQueuedTurn: %v", err)
	}

	snapshot := h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return len(steerMarkers(s)) == 1 })
	note := steerMarkers(snapshot)[0].activity
	var detail struct {
		SourceTurnID string `json:"sourceTurnId"`
	}
	if err := json.Unmarshal(note.Detail, &detail); err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Turns) != 1 || note.TurnID != snapshot.Turns[0].ID || detail.SourceTurnID != queued.ID {
		t.Fatalf("note on turn %q naming %q, turns %+v; want the running turn naming %q", note.TurnID, detail.SourceTurnID, snapshot.Turns, queued.ID)
	}
}
