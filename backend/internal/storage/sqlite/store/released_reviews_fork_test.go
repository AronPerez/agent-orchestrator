package store_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A review is listed while a turn in its chat is open and nothing owns the chat, or its
// worker has ended, also once its reviewer is archived or works in a terminal.
func TestListReleasedReviewsWithOpenTurns(t *testing.T) {
	ctx := context.Background()
	release := func(w reviewedWorker) error { return w.s.ReleaseReviewChat(ctx, w.reviewID, testNow) }
	for name, tc := range map[string]struct {
		change []func(reviewedWorker) error
		listed bool
	}{
		"released": {[]func(reviewedWorker) error{release}, true},
		"archived": {[]func(reviewedWorker) error{release, func(w reviewedWorker) error {
			return w.s.ArchiveReviewsBySession(ctx, w.worker.ID, testNow)
		}}, true},
		"in a terminal": {[]func(reviewedWorker) error{release, func(w reviewedWorker) error {
			_, err := w.s.SetReviewInterfaceMode(ctx, w.reviewID, domain.ReviewerInterfaceTUI, testNow)
			return err
		}}, true},
		"still owned": {nil, false},
		"owned, but its worker has ended": {[]func(reviewedWorker) error{func(w reviewedWorker) error {
			w.worker.IsTerminated = true
			return w.s.UpdateSession(ctx, w.worker)
		}}, true},
		"without an open turn": {[]func(reviewedWorker) error{func(w reviewedWorker) error {
			_, err := w.s.CleanupOwnedReviewControllerWork(ctx, w.reviewID, w.reviewChat.ID, "review-generation", testNow.Add(time.Minute))
			return err
		}, release}, false},
	} {
		t.Run(name, func(t *testing.T) {
			w := seedBusyReviewer(t)
			for _, change := range tc.change {
				mustNoError(t, change(w))
			}
			got, err := w.s.ListReleasedReviewsWithOpenTurns(ctx)
			mustNoError(t, err)
			if want := []string{w.reviewID}; slices.Equal(got, want) != tc.listed || (!tc.listed && len(got) != 0) {
				t.Fatalf("listed %q, want the review listed = %v", got, tc.listed)
			}
		})
	}
}
