package chat_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

func TestPromotedQueuedTurnKeepsItsSenderSession(t *testing.T) {
	h, _ := steerHarness(t)
	ctx := context.Background()
	queued, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{
		Text: "[from sender-1] Refresh the guide.", ClientMessageID: "from-session",
		Origin: domain.MessageOriginAutomation, AuthoredByUser: true,
		SenderSessionID: "sender-1", SenderProjectID: "sender-project", SenderDisplayName: "Release notes draft",
	})
	if err != nil {
		t.Fatalf("queue: %v", err)
	}
	if _, err := h.svc.PromoteQueuedTurn(ctx, testSession, queued.ID); err != nil {
		t.Fatalf("PromoteQueuedTurn: %v", err)
	}
	snapshot := h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return len(steerMarkers(s)) == 1 })
	var detail map[string]any
	if err := json.Unmarshal(steerMarkers(snapshot)[0].activity.Detail, &detail); err != nil {
		t.Fatalf("decode steer detail: %v", err)
	}
	if detail["senderSessionId"] != "sender-1" || detail["senderProjectId"] != "sender-project" {
		t.Fatalf("steer sender = %v %v %v, want sender-1 sender-project",
			detail["senderSessionId"], detail["senderProjectId"], detail["senderDisplayName"])
	}
}
