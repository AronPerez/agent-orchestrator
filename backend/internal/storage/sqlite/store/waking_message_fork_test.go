package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A chat that no longer sleeps keeps a message no agent took only when the
// message says that its agent is still starting, and never once the chat ended.
func TestAMessageWithNoAgentIsSavedOnlyWhileItsChatWakes(t *testing.T) {
	ctx := context.Background()
	s, session, conversation := seededChatConversation(t)
	save := func(id string, waking bool) (bool, error) {
		return s.AppendUserMessage(ctx, conversation.ID, session.ID, "", domain.ConversationMessage{
			ID: "message-" + id, Origin: domain.MessageOriginHuman, Text: id, WhileWaking: waking,
		}, "turn-"+id, time.Now())
	}

	if created, err := save("awake", false); created || !errors.Is(err, domain.ErrSessionNotProvisioning) {
		t.Errorf("no wake: saved %v, %v, want it refused", created, err)
	}
	if created, err := save("waking", true); !created || err != nil {
		t.Errorf("during a wake: saved %v, %v, want it saved", created, err)
	}
	session.IsTerminated = true
	mustNoError(t, s.UpdateSession(ctx, session))
	if created, err := save("ended", true); created || !errors.Is(err, domain.ErrSessionNotProvisioning) {
		t.Errorf("after the chat ended: saved %v, %v, want it refused", created, err)
	}
}
