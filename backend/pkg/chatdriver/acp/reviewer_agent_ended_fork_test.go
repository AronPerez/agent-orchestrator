package acp

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// reviewMessageOpen reports whether the reviewer's message still counts as arriving.
func (c *reviewedChat) reviewMessageOpen() bool {
	c.t.Helper()
	conversation, err := c.st.ConversationForReview(context.Background(), testReview)
	if err != nil {
		c.t.Fatal(err)
	}
	snapshot, err := c.st.LoadConversationSnapshot(context.Background(), conversation.ID)
	if err != nil {
		c.t.Fatal(err)
	}
	for _, message := range snapshot.Messages {
		if message.Role == domain.MessageRoleAssistant && message.Streaming {
			return true
		}
	}
	return false
}

// Nobody goes on with a reviewer's turn once its agent died, so it ends without
// a restart of the service. Its worker works on, and no host is told to stop.
func TestAReviewersTurnEndsOnceItsOwnAgentIsGone(t *testing.T) {
	chat := newReviewedChat(t)
	stopped := chat.detachReviewer()
	chat.startReviewer()
	if !chat.reviewMessageOpen() {
		t.Fatal("the reviewer is not in the middle of a message")
	}
	chat.reviewer.killAgent()
	chat.waitForReview("the turn of the gone reviewer never ended", domain.TurnStateFailed, "The change", domain.ActivityStatusFailed)
	if chat.reviewMessageOpen() {
		t.Fatal("the message of the gone reviewer still counts as arriving")
	}
	chat.expectAnswer("once its reviewer was gone", domain.TurnStateRunning, "The build", true)
	chat.writeUpdate(namedText("message-1", " passed"))
	chat.waitForAnswer("The build passed", true)
	chat.expectAnswer("after its reviewer was gone", domain.TurnStateRunning, "The build passed", true)
	if len(*stopped) != 0 {
		t.Fatalf("hosts told to stop = %q, want none", *stopped)
	}
}
