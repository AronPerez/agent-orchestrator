package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestRetiringAControllerFinishesTheMessageItWasAt(t *testing.T) {
	ctx := context.Background()
	w := seedReviewedWorker(t)
	chat, review := storedMessages(t, w.s, w.chat.ID), storedMessages(t, w.s, w.reviewChat.ID)
	now := testNow.Add(time.Minute)
	for _, at := range []time.Time{now, now.Add(time.Hour)} {
		mustNoError(t, w.s.CloseRetiredController(ctx, w.worker.ID, at))
		expectOnlyFinished(t, chat, storedMessages(t, w.s, w.chat.ID), now, "answer-now")
		expectOnlyFinished(t, review, storedMessages(t, w.s, w.reviewChat.ID), now)
	}
}

// An ended orchestrator's message is over. The one the current orchestrator took
// over is not, although its turn began under the ended one and is moved here.
func TestStartupFinishesOnlyTheMessageOfTheEndedOrchestrator(t *testing.T) {
	f := seedOldRestart(t, oldRows{})
	startAnswer(t, f.s, f.conversation, "provider-a", "answer-a")
	startAnswer(t, f.s, f.conversation, "provider-b", "answer-b")
	before := storedMessages(t, f.s, f.conversation)
	f.settle(t)
	after := storedMessages(t, f.s, f.conversation)

	ended, current := after["answer-a"], after["answer-b"]
	if ended.Streaming || ended.Text != before["answer-a"].Text {
		t.Errorf("message of the ended orchestrator = %+v, want it finished with its text", ended)
	}
	if !current.Streaming || current.Text != before["answer-b"].Text {
		t.Errorf("message of the current orchestrator = %+v, want it open with its text", current)
	}
	if current.Revision == before["answer-b"].Revision {
		t.Error("the message was not moved to the current orchestrator, so this proves nothing about a move")
	}
	f.settle(t)
	expectOnlyFinished(t, after, storedMessages(t, f.s, f.conversation), histClock)

	// The current orchestrator goes on with its message and ends it.
	ctx := context.Background()
	mustNoError(t, f.s.AppendAssistantDelta(ctx, f.conversation, "answer-b", "provider-b", " and more", "unused", histClock))
	mustNoError(t, f.s.SettleTurn(ctx, f.conversation, "provider-b", domain.TurnStateCompleted, "", histClock))
	if got := storedMessages(t, f.s, f.conversation)["answer-b"]; got.Streaming || got.Text != "Half of answer-b and more" {
		t.Errorf("message after the turn = %+v, want it whole and finished", got)
	}
}

// A new orchestrator takes the project's chat over from one that ended mid-message.
func TestTakingOverAProjectChatFinishesTheEndedOrchestratorsMessage(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	seedProject(t, s, "takeover")
	orchestrator := func() domain.SessionRecord {
		record := sampleRecord("takeover")
		record.Kind, record.Mode = domain.KindOrchestrator, domain.SessionModeChat
		record, err := s.CreateSession(ctx, record)
		mustNoError(t, err)
		mustNoError(t, s.ClaimChatControllerGeneration(ctx, record.ID, "gen-"+string(record.ID)))
		return record
	}
	ended := orchestrator()
	chat, err := s.CreateConversation(ctx, "project-chat", domain.ConversationScopeProject, "takeover", ended.ID, histClock)
	mustNoError(t, err)
	_, err = s.AppendUserMessage(ctx, chat.ID, ended.ID, "gen-"+string(ended.ID), domain.ConversationMessage{
		ID: "goal", Text: "a goal", Origin: domain.MessageOriginHuman,
	}, "goal-turn", histClock)
	mustNoError(t, err)
	mustNoError(t, s.BindTurnToProvider(ctx, "goal-turn", "provider-goal", histClock))
	startAnswer(t, s, chat.ID, "provider-goal", "answer")
	before := storedMessages(t, s, chat.ID)
	ended.IsTerminated = true
	mustNoError(t, s.UpdateSession(ctx, ended))

	now := histClock.Add(time.Minute)
	_, err = s.CreateConversation(ctx, "unused", domain.ConversationScopeProject, "takeover", orchestrator().ID, now)
	mustNoError(t, err)
	expectOnlyFinished(t, before, storedMessages(t, s, chat.ID), now, "answer")
}
