package review

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"sync"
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

func (f *fakeStore) ConversationForReview(_ context.Context, id string) (domain.ConversationRecord, error) {
	if _, found := f.settledChats[id]; !found {
		return domain.ConversationRecord{}, domain.ErrNoConversation
	}
	return domain.ConversationRecord{ID: "chat-" + id, Settings: f.chatSettings}, nil
}

func (f *fakeStore) ReviewerTurnSettlement(_ context.Context, id, _ string) (time.Time, bool, error) {
	return time.Time{}, f.settledChats[id], nil
}

// lostReviewerWithoutAPass has a Chat reviewer with an open turn and no
// connection, whose pass the startup check already ended.
func lostReviewerWithoutAPass(t *testing.T) (*fakeStore, *fakeLauncher, *Engine) {
	t.Helper()
	store, launcher, eng := reviewFromBeforeARestart(t, domain.ReviewerInterfaceChat, "", "1")
	store.runs[0].Status, store.runs[0].FailureReason = domain.ReviewRunFailed, domain.ReviewFailureDaemonRestarted
	store.settledChats = map[string]bool{"rev-1": false}
	return store, launcher, eng
}

// A cancel also stops a reviewer that has no pass left, but only one that still
// has work open and that nothing is connected to. Its finished pass stays as it is.
func TestCancelStopsALostReviewerWithoutAPass(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*fakeStore, *fakeLauncher)
		stops  int
	}{
		"lost":                          {func(*fakeStore, *fakeLauncher) {}, 1},
		"lost while its handle is kept": {func(s *fakeStore, _ *fakeLauncher) { s.review.ReviewerHandleID = "review-chat:rev-1" }, 1},
		"without an open turn":          {func(s *fakeStore, _ *fakeLauncher) { s.settledChats["rev-1"] = true }, 0},
		"without a chat":                {func(s *fakeStore, _ *fakeLauncher) { s.settledChats = nil }, 0},
		"connected":                     {func(_ *fakeStore, l *fakeLauncher) { l.alive = true }, 0},
		"connected and idle":            {func(s *fakeStore, l *fakeLauncher) { l.alive, s.settledChats["rev-1"] = true, true }, 0},
		"archived":                      {func(s *fakeStore, _ *fakeLauncher) { s.review.IsArchived = true }, 0},
		"in a terminal":                 {func(s *fakeStore, _ *fakeLauncher) { s.review.InterfaceMode = domain.ReviewerInterfaceTUI }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			store, launcher, eng := lostReviewerWithoutAPass(t)
			tc.change(store, launcher)
			finished(t, cancelInBackground(t, eng))
			if launcher.destroyCalls != tc.stops || launcher.cancelled {
				t.Fatalf("stopped %d times, want %d; interrupted = %v", launcher.destroyCalls, tc.stops, launcher.cancelled)
			}
			if tc.stops > 0 && launcher.destroyedHandle != "review-chat:rev-1" {
				t.Fatalf("stopped %q, want its own host", launcher.destroyedHandle)
			}
			if run := store.runs[0]; run.Status != domain.ReviewRunFailed || run.FailureReason != domain.ReviewFailureDaemonRestarted {
				t.Fatalf("the finished pass is now %s, %q", run.Status, run.FailureReason)
			}
		})
	}
}

// The pass of another reviewer neither hides a lost reviewer nor is hidden by it.
// It is recorded as cancelled even when the lost reviewer cannot be stopped.
func TestCancelStopsALostReviewerNextToAnotherOnesPass(t *testing.T) {
	for name, stopErr := range map[string]error{"stops": nil, "does not stop": errors.New("the host did not stop")} {
		t.Run(name, func(t *testing.T) {
			store, launcher, eng := lostReviewerWithoutAPass(t)
			store.reviews = map[domain.ReviewerHarness]domain.Review{
				domain.ReviewerCodex: *store.review,
				domain.ReviewerClaudeCode: {ID: "rev-2", SessionID: "mer-1", Harness: domain.ReviewerClaudeCode,
					InterfaceMode: domain.ReviewerInterfaceTUI, ReviewerHandleID: "review-mer-1-claude"},
			}
			store.runs = append(store.runs, domain.ReviewRun{ID: "run-2", ReviewID: "rev-2", SessionID: "mer-1", Harness: domain.ReviewerClaudeCode,
				PRURL: "https://github.com/o/r/pull/1", TargetSHA: "sha1", Status: domain.ReviewRunRunning})
			launcher.destroyErr = stopErr
			if _, err := eng.Cancel(t.Context(), "mer-1"); !errors.Is(err, stopErr) {
				t.Fatalf("the cancel returned %v, want %v", err, stopErr)
			}
			if launcher.destroyCalls != 1 || launcher.destroyedHandle != "review-chat:rev-1" || !launcher.cancelled {
				t.Fatalf("stopped %d times, last %q, interrupted = %v", launcher.destroyCalls, launcher.destroyedHandle, launcher.cancelled)
			}
			if first, second := store.runs[0].Status, store.runs[1].Status; first != domain.ReviewRunFailed || second != domain.ReviewRunCancelled {
				t.Fatalf("the passes are %s and %s, want failed and cancelled", first, second)
			}
		})
	}
}

// A reviewer with a pass is stopped with it, and not once more for its open turn.
func TestCancelStopsALostReviewerWithAPassOnce(t *testing.T) {
	store, launcher, eng := reviewFromBeforeARestart(t, domain.ReviewerInterfaceChat, "", "1")
	store.settledChats = map[string]bool{"rev-1": false}
	finished(t, cancelInBackground(t, eng))
	if launcher.destroyCalls != 1 || store.runs[0].Status != domain.ReviewRunCancelled {
		t.Fatalf("stopped %d times, the pass is %s; want once and cancelled", launcher.destroyCalls, store.runs[0].Status)
	}
}

// A lost reviewer that is started again while the cancel waits is left alone,
// and a cancel with nothing to stop does not wait for a review being started.
func TestCancelWithoutAPassAndAReviewBeingStarted(t *testing.T) {
	for name, settled := range map[string]bool{"lost": false, "nothing to stop": true} {
		t.Run(name, func(t *testing.T) {
			store, launcher, eng := lostReviewerWithoutAPass(t)
			store.settledChats["rev-1"] = settled
			reads := readReviews{store, make(chan struct{}, 1)}
			eng.store = reads
			started := sync.OnceFunc(eng.lockWorker("mer-1"))
			defer started()
			done := cancelInBackground(t, eng)
			if !settled {
				select {
				case <-reads.read:
				case <-time.After(10 * time.Second):
					t.Fatal("the cancel did not look at its reviewer before it waited")
				}
				store.runs[0].Status = domain.ReviewRunRunning
				started()
			}
			finished(t, done)
			if launcher.destroyCalls != 0 {
				t.Fatalf("stopped %d times, want never", launcher.destroyCalls)
			}
		})
	}
}

// A lost reviewer that is connected again by the time of the stop is left alone.
func TestCancelLeavesALostReviewerThatReconnected(t *testing.T) {
	_, launcher, eng := lostReviewerWithoutAPass(t)
	looks := 0
	launcher.onAlive = func(context.Context) error {
		looks++
		launcher.alive = looks > 1
		return nil
	}
	finished(t, cancelInBackground(t, eng))
	if looks != 2 || launcher.destroyCalls != 0 {
		t.Fatalf("stopped %d times after %d looks, want never after 2", launcher.destroyCalls, looks)
	}
}

// A second cancel finds nothing to stop once the first one ended the turn.
func TestCancelTwiceStopsALostReviewerOnce(t *testing.T) {
	store, launcher, eng := lostReviewerWithoutAPass(t)
	finished(t, cancelInBackground(t, eng))
	store.settledChats["rev-1"] = true
	before := slices.Clone(store.runs)
	finished(t, cancelInBackground(t, eng))
	if launcher.destroyCalls != 1 || !reflect.DeepEqual(store.runs, before) {
		t.Fatalf("stopped %d times, passes %+v; want once and %+v", launcher.destroyCalls, store.runs, before)
	}
}

// A lost reviewer that cannot be stopped keeps no other one from its stop.
func TestCancelStopsEveryLostReviewer(t *testing.T) {
	store, launcher, eng := lostReviewerWithoutAPass(t)
	second := *store.review
	second.ID, second.Harness = "rev-2", domain.ReviewerClaudeCode
	store.reviews = map[domain.ReviewerHarness]domain.Review{domain.ReviewerCodex: *store.review, domain.ReviewerClaudeCode: second}
	store.settledChats["rev-2"] = false
	launcher.destroyErr, launcher.destroyErrCall = errors.New("the host did not stop"), 1
	if _, err := eng.Cancel(t.Context(), "mer-1"); !errors.Is(err, launcher.destroyErr) || launcher.destroyCalls != 2 {
		t.Fatalf("stopped %d times and returned %v, want 2 and %v", launcher.destroyCalls, err, launcher.destroyErr)
	}
}
