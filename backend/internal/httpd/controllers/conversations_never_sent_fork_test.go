package controllers_test

import (
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
)

// The apps offer Retry on a message without a provider turn only when this is true.
func TestConversationSnapshotSaysWhichFailedMessagesWereNeverSent(t *testing.T) {
	now := time.Now()
	body := conversationSnapshotBody(t, chatsvc.Snapshot{
		Conversation: domain.ConversationRecord{ID: "conversation-1"}, SessionID: domain.SessionID("p1-1"),
		Turns: []domain.ConversationTurn{
			{ID: "never-sent", State: domain.TurnStateFailed, NeverSent: true, RequestedAt: now},
			{ID: "not-known", State: domain.TurnStateFailed, RequestedAt: now},
		},
	})
	turns := body["turns"].([]any)
	if got := turns[0].(map[string]any)["neverSent"]; got != true {
		t.Errorf("neverSent = %#v, want true", got)
	}
	if got, there := turns[1].(map[string]any)["neverSent"]; there {
		t.Errorf("neverSent = %#v where it is not known, want it left out", got)
	}
}
