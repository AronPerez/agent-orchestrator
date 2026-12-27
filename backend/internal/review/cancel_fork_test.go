package review

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// reviewFromBeforeARestart has one reviewer with a running run for each PR.
func reviewFromBeforeARestart(t *testing.T, mode domain.ReviewerInterfaceMode, handle string, prs ...string) (*fakeStore, *fakeLauncher, *Engine) {
	t.Helper()
	store := &fakeStore{review: &domain.Review{ID: "rev-1", SessionID: "mer-1", Harness: domain.ReviewerCodex, InterfaceMode: mode, ReviewerHandleID: handle}}
	for _, pr := range prs {
		store.runs = append(store.runs, domain.ReviewRun{
			ID: "run-" + pr, ReviewID: "rev-1", SessionID: "mer-1", Harness: domain.ReviewerCodex,
			PRURL: "https://github.com/o/r/pull/" + pr, TargetSHA: "sha1", Status: domain.ReviewRunRunning,
		})
	}
	launcher := &fakeLauncher{}
	eng := newEngineForTest(store, fakeSessions{rec: liveWorker(), ok: true}, prAt("sha1"), fakeProjects{}, launcher)
	if !eng.fromPreviousDaemon(store.runs[0]) {
		t.Fatal("the review began after the restart")
	}
	return store, launcher, eng
}

func cancelInBackground(t *testing.T, eng *Engine) <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := eng.Cancel(t.Context(), "mer-1")
		done <- err
	}()
	return done
}

func finished(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the cancel still waits")
	}
}

// Cancelling a reviewer that is connected or runs in a terminal interrupts it.
// It never stops it, and does not wait for a review that is being started.
func TestCancelOnlyInterruptsAReviewerFromBeforeARestart(t *testing.T) {
	for name, tc := range map[string]struct {
		mode   domain.ReviewerInterfaceMode
		handle string
	}{
		"connected":          {domain.ReviewerInterfaceChat, "review-chat:rev-1"},
		"in a terminal":      {domain.ReviewerInterfaceTUI, "review-mer-1"},
		"without a terminal": {domain.ReviewerInterfaceTUI, ""},
	} {
		t.Run(name, func(t *testing.T) {
			store, launcher, eng := reviewFromBeforeARestart(t, tc.mode, tc.handle, "1")
			starting := eng.lockWorker("mer-1")
			defer starting()
			finished(t, cancelInBackground(t, eng))
			if launcher.destroyCalls != 0 || launcher.cancelled != (tc.handle != "") {
				t.Fatalf("stopped %d times, interrupted = %v", launcher.destroyCalls, launcher.cancelled)
			}
			if got := store.runs[0].Status; got != domain.ReviewRunCancelled {
				t.Fatalf("the review run is %s, want cancelled", got)
			}
		})
	}
}

// A reviewer that could not be reconnected is asked to stop once, however many
// pull requests it reviews.
func TestCancelStopsAnUnrestoredReviewerOnce(t *testing.T) {
	store, launcher, eng := reviewFromBeforeARestart(t, domain.ReviewerInterfaceChat, "", "1", "2")
	finished(t, cancelInBackground(t, eng))
	if launcher.destroyCalls != 1 || launcher.destroyedHandle != "review-chat:rev-1" {
		t.Fatalf("stopped %d times, last %q; want its own host once", launcher.destroyCalls, launcher.destroyedHandle)
	}
	for _, run := range store.runs {
		if run.Status != domain.ReviewRunCancelled {
			t.Fatalf("%s is %s, want cancelled", run.ID, run.Status)
		}
	}
}

// readReviews tells when the reviews were read.
type readReviews struct {
	*fakeStore
	read chan struct{}
}

func (s readReviews) ListReviewsBySession(ctx context.Context, id domain.SessionID) ([]domain.Review, error) {
	reviews, err := s.fakeStore.ListReviewsBySession(ctx, id)
	select {
	case s.read <- struct{}{}:
	default:
	}
	return reviews, err
}

// A reviewer that was started again while the cancel waited is left alone.
func TestCancelLeavesAReviewerThatStartedMeanwhile(t *testing.T) {
	store, launcher, eng := reviewFromBeforeARestart(t, domain.ReviewerInterfaceChat, "", "1")
	reads := readReviews{store, make(chan struct{}, 1)}
	eng.store = reads
	started := eng.lockWorker("mer-1")
	done := cancelInBackground(t, eng)
	select {
	case <-reads.read:
	case <-time.After(10 * time.Second):
		t.Error("the cancel did not look at its reviewer before it waited")
	}
	store.review.ReviewerHandleID = "review-chat:rev-1"
	started()
	finished(t, done)
	if launcher.destroyCalls != 0 {
		t.Fatalf("stopped %d times, want never", launcher.destroyCalls)
	}
}

// While the service starts, a cancel that a terminal reviewer does not take
// still leaves its pass running, so the person can cancel again.
func TestCancelDuringTheStartLeavesATerminalPassToItsReviewer(t *testing.T) {
	s := newLifecycleEngine(t, &fakeLauncher{handle: "review-mer-1", alive: true})
	run := s.trigger(t)
	s.restartBeforeBoot(t, &fakeLauncher{handle: "review-mer-1", alive: true, cancelErr: errors.New("no answer")}, RunLifecycleConfig{})
	if _, err := s.Cancel(t.Context(), s.worker.ID); err == nil {
		t.Fatal("the cancel hides that the reviewer did not take it")
	}
	wantRun(t, s.run(t, run.ID), domain.ReviewRunRunning, "")
}
