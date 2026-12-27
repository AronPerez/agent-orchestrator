package store_test

import (
	"context"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

// startAnswer has the agent begin a message in the turn it runs as providerTurn.
func startAnswer(t *testing.T, s *sqlite.Store, conversation, providerTurn, id string) {
	t.Helper()
	mustNoError(t, s.AppendAssistantDelta(context.Background(), conversation, id, providerTurn, "Half of "+id, id, histClock))
}

func storedMessages(t *testing.T, s *sqlite.Store, conversation string) map[string]domain.ConversationMessage {
	t.Helper()
	snapshot, err := s.LoadConversationSnapshot(context.Background(), conversation)
	mustNoError(t, err)
	messages := map[string]domain.ConversationMessage{}
	for _, message := range snapshot.Messages {
		messages[message.ID] = message
	}
	return messages
}

// expectOnlyFinished wants the named messages finished with the text they had, and
// every other message untouched.
func expectOnlyFinished(t *testing.T, before, after map[string]domain.ConversationMessage, now time.Time, finished ...string) {
	t.Helper()
	want := maps.Clone(before)
	for _, id := range finished {
		message := want[id]
		if !message.Streaming {
			t.Fatalf("%s was not open: %+v", id, message)
		}
		message.Streaming, message.Revision, message.UpdatedAt = false, message.Revision+1, now
		want[id] = message
	}
	if len(after) != len(want) {
		t.Fatalf("%d messages, want %d", len(after), len(want))
	}
	for id, message := range want {
		if !reflect.DeepEqual(after[id], message) {
			t.Errorf("%s = %+v\nwant %+v", id, after[id], message)
		}
	}
}

type reviewedWorker struct {
	s                *sqlite.Store
	worker           domain.SessionRecord
	chat, reviewChat domain.ConversationRecord
	reviewID         string
}

// seedReviewedWorker is a worker and its reviewer, each in the middle of a message.
// The worker's chat also has a message an older version left open, and one of the
// user's that still waits.
func seedReviewedWorker(t *testing.T) reviewedWorker {
	t.Helper()
	ctx := context.Background()
	s, worker, chat := seededChatConversation(t)
	for _, turn := range []string{"old", "now"} {
		appendBranchPrompt(t, s, worker, chat, "generation-root", turn, turn+" text")
		mustNoError(t, s.BindTurnToProvider(ctx, "turn-"+turn, "provider-"+turn, testNow))
		startAnswer(t, s, chat.ID, "provider-"+turn, "answer-"+turn)
		if turn == "old" {
			mustNoError(t, s.SettleTurnByID(ctx, "turn-old", domain.TurnStateFailed, "the agent stopped", testNow))
		}
	}
	appendBranchPrompt(t, s, worker, chat, "generation-root", "waiting", "waiting text")

	const reviewID = "review-1"
	mustNoError(t, s.UpsertReview(ctx, domain.Review{
		ID: reviewID, SessionID: worker.ID, ProjectID: worker.ProjectID,
		Harness: domain.ReviewerCodex, CreatedAt: testNow, UpdatedAt: testNow,
	}))
	reviewChat, err := s.CreateReviewConversation(ctx, "review-chat", reviewID, worker.ProjectID, worker.ID, testNow)
	mustNoError(t, err)
	claimed, err := s.ClaimReviewChatController(ctx, reviewID, "review-thread", "review-generation", testNow)
	if err != nil || !claimed {
		t.Fatalf("claim reviewer controller: claimed=%v err=%v", claimed, err)
	}
	if _, err := s.AppendReviewUserMessage(ctx, reviewChat.ID, worker.ID, reviewID, "review-generation", domain.ConversationMessage{
		ID: "review-message", Text: "Review the change", Origin: domain.MessageOriginHuman,
	}, "review-turn", testNow); err != nil {
		t.Fatal(err)
	}
	mustNoError(t, s.BindTurnToProvider(ctx, "review-turn", "provider-review", testNow))
	startAnswer(t, s, reviewChat.ID, "provider-review", "answer-review")
	return reviewedWorker{s: s, worker: worker, chat: chat, reviewChat: reviewChat, reviewID: reviewID}
}

func TestEndingAChatsWorkFinishesItsMessages(t *testing.T) {
	now := testNow.Add(time.Minute)
	for name, end := range map[string]func(context.Context, reviewedWorker, time.Time) error{
		"restart": func(ctx context.Context, w reviewedWorker, now time.Time) error {
			return w.s.SettleOrphanedTurns(ctx, w.worker.ID, w.chat.ID, now)
		},
		"controller exit": func(ctx context.Context, w reviewedWorker, now time.Time) error {
			_, err := w.s.CleanupOwnedControllerWork(ctx, w.worker.ID, w.chat.ID, "generation-root", true, now)
			return err
		},
		"controller exit that keeps what waits": func(ctx context.Context, w reviewedWorker, now time.Time) error {
			_, err := w.s.CleanupOwnedControllerWorkKeepingWaiting(ctx, w.worker.ID, w.chat.ID, "generation-root", now)
			return err
		},
		"quit": func(ctx context.Context, w reviewedWorker, now time.Time) error {
			_, err := w.s.CleanupOwnedControllerWorkForQuit(ctx, w.worker.ID, w.chat.ID, "generation-root", now)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			w := seedReviewedWorker(t)
			before, review := storedMessages(t, w.s, w.chat.ID), storedMessages(t, w.s, w.reviewChat.ID)
			for _, at := range []time.Time{now, now.Add(time.Hour)} { // a second time changes nothing
				mustNoError(t, end(ctx, w, at))
				expectOnlyFinished(t, before, storedMessages(t, w.s, w.chat.ID), now, "answer-old", "answer-now")
				// The reviewer is an agent of its own and may still be writing.
				expectOnlyFinished(t, review, storedMessages(t, w.s, w.reviewChat.ID), now)
			}
		})
	}
}

func TestControllerThatLostItsChatLeavesTheMessagesOpen(t *testing.T) {
	w := seedReviewedWorker(t)
	before := storedMessages(t, w.s, w.chat.ID)
	owned, err := w.s.CleanupOwnedControllerWork(context.Background(), w.worker.ID, w.chat.ID, "an-older-generation", true, testNow)
	if err != nil || owned {
		t.Fatalf("cleanup: owned=%v err=%v", owned, err)
	}
	expectOnlyFinished(t, before, storedMessages(t, w.s, w.chat.ID), testNow)
}

func TestEndingAReviewersWorkFinishesItsMessage(t *testing.T) {
	ctx := context.Background()
	w := seedReviewedWorker(t)
	chat, review := storedMessages(t, w.s, w.chat.ID), storedMessages(t, w.s, w.reviewChat.ID)
	now := testNow.Add(time.Minute)

	owned, err := w.s.CleanupOwnedReviewControllerWork(ctx, w.reviewID, w.reviewChat.ID, "an-older-generation", now)
	if err != nil || owned {
		t.Fatalf("cleanup of an older generation: owned=%v err=%v", owned, err)
	}
	expectOnlyFinished(t, review, storedMessages(t, w.s, w.reviewChat.ID), now)

	for _, at := range []time.Time{now, now.Add(time.Hour)} {
		if _, err := w.s.CleanupOwnedReviewControllerWork(ctx, w.reviewID, w.reviewChat.ID, "review-generation", at); err != nil {
			t.Fatal(err)
		}
		expectOnlyFinished(t, review, storedMessages(t, w.s, w.reviewChat.ID), now, "answer-review")
		expectOnlyFinished(t, chat, storedMessages(t, w.s, w.chat.ID), now)
	}
}
