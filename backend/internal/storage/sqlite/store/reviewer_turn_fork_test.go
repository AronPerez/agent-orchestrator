package store_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// seedBusyReviewer is seedReviewedWorker with a command running in both turns and
// a message that waits for the reviewer.
func seedBusyReviewer(t *testing.T) reviewedWorker {
	t.Helper()
	ctx := context.Background()
	w := seedReviewedWorker(t)
	for conversation, turn := range map[string]string{w.chat.ID: "provider-now", w.reviewChat.ID: "provider-review"} {
		mustNoError(t, w.s.UpsertActivity(ctx, conversation, turn, domain.ConversationActivity{
			ID: "command-" + turn, ProviderItemID: "command-" + turn, Kind: domain.ActivityKindCommand,
			Status: domain.ActivityStatusRunning, Summary: "run checks",
		}, testNow))
	}
	_, err := w.s.AppendReviewUserMessage(ctx, w.reviewChat.ID, w.worker.ID, w.reviewID, "review-generation", domain.ConversationMessage{
		ID: "review-waiting", Text: "Look at the tests too", Origin: domain.MessageOriginHuman,
	}, "review-turn-waiting", testNow)
	mustNoError(t, err)
	return w
}

func (w reviewedWorker) snapshots(t *testing.T) (worker, review store.ConversationSnapshot) {
	t.Helper()
	worker, err := w.s.LoadConversationSnapshot(context.Background(), w.chat.ID)
	mustNoError(t, err)
	review, err = w.s.LoadConversationSnapshot(context.Background(), w.reviewChat.ID)
	mustNoError(t, err)
	return worker, review
}

// A reviewer's turns name its worker's session too, but its agent is another one:
// ending the worker's work, however it ends, leaves the reviewer's alone.
func TestEndingAWorkersWorkLeavesItsReviewersAlone(t *testing.T) {
	const failed, interrupted, queued = domain.TurnStateFailed, domain.TurnStateInterrupted, domain.TurnStateQueued
	for name, tc := range map[string]struct {
		end          func(context.Context, reviewedWorker, time.Time) error
		now, waiting domain.TurnState // how the worker's own turns end
	}{
		"restart": {func(ctx context.Context, w reviewedWorker, now time.Time) error {
			return w.s.SettleOrphanedTurns(ctx, w.worker.ID, w.chat.ID, now)
		}, failed, failed},
		"controller exit": {func(ctx context.Context, w reviewedWorker, now time.Time) error {
			_, err := w.s.CleanupOwnedControllerWork(ctx, w.worker.ID, w.chat.ID, "generation-root", true, now)
			return err
		}, failed, failed},
		"controller exit that keeps what waits": {func(ctx context.Context, w reviewedWorker, now time.Time) error {
			_, err := w.s.CleanupOwnedControllerWorkKeepingWaiting(ctx, w.worker.ID, w.chat.ID, "generation-root", now)
			return err
		}, failed, queued},
		"quit": {func(ctx context.Context, w reviewedWorker, now time.Time) error {
			_, err := w.s.CleanupOwnedControllerWorkForQuit(ctx, w.worker.ID, w.chat.ID, "generation-root", now)
			return err
		}, interrupted, failed},
		"archive": {func(ctx context.Context, w reviewedWorker, now time.Time) error {
			return w.s.CloseRetiredController(ctx, w.worker.ID, now)
		}, failed, queued},
	} {
		t.Run(name, func(t *testing.T) {
			w := seedBusyReviewer(t)
			_, before := w.snapshots(t)
			states := turnStates(t, w.s, w.reviewChat.ID)
			mustNoError(t, tc.end(context.Background(), w, testNow.Add(time.Minute)))
			worker, after := w.snapshots(t)

			if got, want := turnStates(t, w.s, w.chat.ID), (map[string]domain.TurnState{
				"turn-old": failed, "turn-now": tc.now, "turn-waiting": tc.waiting,
			}); !reflect.DeepEqual(got, want) {
				t.Errorf("turns of the worker = %v, want %v", got, want)
			}
			if got := worker.Activities[0].Status; got != domain.ActivityStatusFailed {
				t.Errorf("command of the worker is %s, want failed", got)
			}
			if !reflect.DeepEqual(after.Turns, before.Turns) {
				t.Errorf("turns of the reviewer changed from %v to %v", states, turnStates(t, w.s, w.reviewChat.ID))
			}
			if !reflect.DeepEqual(after.Activities, before.Activities) {
				t.Errorf("command of the reviewer changed from %s to %s", before.Activities[0].Status, after.Activities[0].Status)
			}
		})
	}
}

// The reviewer's own cleanup is what ends its work.
func TestEndingAReviewersWorkEndsItsTurns(t *testing.T) {
	w := seedBusyReviewer(t)
	before, _ := w.snapshots(t)
	owned, err := w.s.CleanupOwnedReviewControllerWork(context.Background(), w.reviewID, w.reviewChat.ID, "review-generation", testNow.Add(time.Minute))
	if err != nil || !owned {
		t.Fatalf("cleanup: owned=%v err=%v", owned, err)
	}
	after, review := w.snapshots(t)
	if got, want := turnStates(t, w.s, w.reviewChat.ID), (map[string]domain.TurnState{
		"review-turn": domain.TurnStateFailed, "review-turn-waiting": domain.TurnStateFailed,
	}); !reflect.DeepEqual(got, want) {
		t.Errorf("turns of the reviewer = %v, want %v", got, want)
	}
	if got := review.Activities[0].Status; got != domain.ActivityStatusFailed {
		t.Errorf("command of the reviewer is %s, want failed", got)
	}
	if !reflect.DeepEqual(after.Turns, before.Turns) || !reflect.DeepEqual(after.Activities, before.Activities) {
		t.Error("the worker's work changed with its reviewer's")
	}
}
