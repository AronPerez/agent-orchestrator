package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// Only an idle stop marks a reviewer as sleeping, until its agent, its worker or a
// person ends that.
func TestAnIdleStopMarksItsReviewer(t *testing.T) {
	now := testNow.Add(time.Hour)
	for name, tc := range map[string]struct {
		act  func(context.Context, reviewedWorker, domain.Review) error
		kept bool
	}{
		"nothing happens": {kept: true, act: func(context.Context, reviewedWorker, domain.Review) error { return nil }},
		"a start that reaches no agent": {kept: true, act: func(ctx context.Context, w reviewedWorker, _ domain.Review) error {
			_, err := w.s.CreateReviewConversation(ctx, "unused", w.reviewID, w.worker.ProjectID, w.worker.ID, now)
			return err
		}},
		"a controller claims the chat": {act: func(ctx context.Context, w reviewedWorker, _ domain.Review) error {
			_, err := w.s.ClaimReviewChatController(ctx, w.reviewID, "review-thread", "next-generation", now)
			return err
		}},
		"a handle is stored": {act: func(ctx context.Context, w reviewedWorker, r domain.Review) error {
			r.ReviewerHandleID = "chat:" + w.reviewID
			return w.s.UpsertReview(ctx, r)
		}},
		"its worker ends": {act: func(ctx context.Context, w reviewedWorker, _ domain.Review) error {
			return w.s.ClearReviewerHandle(ctx, w.worker.ID)
		}},
		"it is stopped": {act: func(ctx context.Context, w reviewedWorker, r domain.Review) error {
			return w.s.ClearReviewerHandleByHarness(ctx, w.worker.ID, r.Harness)
		}},
		"it is archived": {act: func(ctx context.Context, w reviewedWorker, _ domain.Review) error {
			return w.s.ArchiveReviewsBySession(ctx, w.worker.ID, now)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			w := seedReviewedWorker(t)
			read := func() domain.Review {
				t.Helper()
				review, found, err := w.s.GetReviewByID(ctx, w.reviewID)
				if err != nil || !found {
					t.Fatalf("read the reviewer: found=%v err=%v", found, err)
				}
				return review
			}
			running := read()
			running.ReviewerHandleID = "chat:" + w.reviewID
			mustNoError(t, w.s.UpsertReview(ctx, running))
			if at := read().IdleStoppedAt; at != nil {
				t.Fatalf("a running reviewer is marked as stopped at %v", at)
			}
			if cleared, err := w.s.ClearStoppedReviewerHandle(ctx, running, now); err != nil || !cleared {
				t.Fatalf("idle stop: cleared=%v err=%v", cleared, err)
			}
			stopped := read()
			if stopped.IdleStoppedAt == nil || !stopped.IdleStoppedAt.Equal(now) || stopped.ReviewerHandleID != "" {
				t.Fatalf("after the idle stop: %+v", stopped)
			}
			mustNoError(t, tc.act(ctx, w, stopped))
			if kept := read().IdleStoppedAt != nil; kept != tc.kept {
				t.Fatalf("still marked: %v, want %v", kept, tc.kept)
			}
		})
	}
}
