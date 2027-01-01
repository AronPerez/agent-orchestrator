package chat_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// unprovenReviewer is a lost reviewer that the first looks did not prove gone.
type unprovenReviewer struct {
	*lostReviewer
	proven atomic.Bool
	looks  atomic.Int32
}

func newUnprovenReviewer(t *testing.T) *unprovenReviewer {
	t.Helper()
	r := &unprovenReviewer{lostReviewer: newLostReviewer(t)}
	r.lookQuickly()
	r.drop()
	r.svc.WaitForLostAgentChecks()
	r.await(domain.TurnStateRunning)
	return r
}

func (r *unprovenReviewer) lookQuickly() {
	r.svc.SetReviewerLookInterval(time.Millisecond)
	r.svc.SetLostAgentCheck(func(domain.SessionID) bool { r.looks.Add(1); return r.proven.Load() }, quickLooks...)
}

// restart replaces the service by a new one over the same store.
func (r *unprovenReviewer) restart() {
	r.t.Helper()
	r.svc.StopAll(context.Background())
	r.svc.WaitForReviewerLooks()
	r.serve()
	r.lookQuickly()
}

// awaitLooks waits for n more looks.
func (r *unprovenReviewer) awaitLooks(n int32) {
	r.t.Helper()
	want := r.looks.Load() + n
	for deadline := time.Now().Add(5 * time.Second); r.looks.Load() < want; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			r.t.Fatalf("the service looked %d times, want %d", r.looks.Load(), want)
		}
	}
}

// awaitNoLooks waits until the service has stopped looking.
func (r *unprovenReviewer) awaitNoLooks() {
	r.t.Helper()
	ended := make(chan struct{})
	go func() { r.svc.WaitForReviewerLooks(); close(ended) }()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		r.t.Fatal("the service still looks for the reviewer")
	}
}

func (r *unprovenReviewer) warnings() int {
	return strings.Count(r.log.String(), "reviewer not proven gone")
}

func (r *unprovenReviewer) generation() string {
	r.t.Helper()
	review, found, err := r.st.GetReviewByID(context.Background(), lostReview)
	if err != nil || !found {
		r.t.Fatalf("read the review: found=%v err=%v", found, err)
	}
	return review.ControllerGeneration
}

// Proof that comes after the first looks still ends the turn.
func TestALostReviewersTurnEndsOnLateProof(t *testing.T) {
	r := newUnprovenReviewer(t)
	r.awaitLooks(5)
	r.await(domain.TurnStateRunning)

	r.proven.Store(true)

	r.await(domain.TurnStateFailed)
	r.awaitNoLooks()
	if got := r.warnings(); got != 1 {
		t.Fatalf("warnings = %d, want one for all looks; log:\n%s", got, r.log)
	}
	if stops := r.stops.Load(); stops != 0 {
		t.Fatalf("hosts told to stop = %d, want none", stops)
	}
}

// A close that fails is tried again by the next look, and logged once.
func TestALostReviewersTurnEndsOnceAFailedCloseIsRetried(t *testing.T) {
	r := newUnprovenReviewer(t)
	r.failedCommits.Store(3)

	r.proven.Store(true)

	r.await(domain.TurnStateFailed)
	r.awaitNoLooks()
	if got := strings.Count(r.log.String(), "level=ERROR msg=\"look for a lost reviewer\""); got != 1 {
		t.Fatalf("logged %d times, want once for all failed closes; log:\n%s", got, r.log)
	}
}

func TestALostReviewersFirstCloseIsRetried(t *testing.T) {
	for _, proof := range []string{"stop", "disconnect"} {
		t.Run(proof, func(t *testing.T) {
			r := newLostReviewer(t)
			r.svc.SetReviewerLookInterval(time.Millisecond)
			r.failedCommits.Store(3)
			var probes atomic.Int32
			r.svc.SetLostAgentCheck(func(domain.SessionID) bool {
				return probes.Add(1) == 1 && proof == "disconnect"
			})
			r.drop()
			r.svc.WaitForLostAgentChecks()
			var wantStops int32
			if proof == "stop" {
				r.svc.StopReviewerLooks()
				probes.Store(0)
				wantStops = 1
				r.stopErr = errOnlyHostExited
				if err := r.svc.StopForOwner(t.Context(), r.owner()); err != nil {
					t.Fatal(err)
				}
			}

			r.await(domain.TurnStateFailed)
			r.svc.WaitForReviewerLooks()
			if probes.Load() != 1 || r.stops.Load() != wantStops {
				t.Fatalf("got %d probes and %d stops, want 1 probe and %d stops", probes.Load(), r.stops.Load(), wantStops)
			}
			if got := strings.Count(r.log.String(), "level=ERROR"); got != 1 {
				t.Fatalf("logged %d errors, want one for all failed closes; log:\n%s", got, r.log)
			}
		})
	}
}

func TestRepeatedStopKeepsProofForTheSameReviewer(t *testing.T) {
	r := newLostReviewer(t)
	r.svc.SetReviewerLookInterval(50 * time.Millisecond)
	r.svc.SetLostAgentCheck(func(domain.SessionID) bool { return false })
	r.drop()
	r.svc.WaitForLostAgentChecks()
	r.svc.StopReviewerLooks()

	r.failedCommits.Store(1)
	for _, stopErr := range []error{errOnlyHostExited, context.DeadlineExceeded} {
		r.stopErr = stopErr
		if err := r.svc.StopForOwner(t.Context(), r.owner()); err != nil {
			t.Fatal(err)
		}
	}
	r.await(domain.TurnStateFailed)
	r.svc.WaitForReviewerLooks()
}

func TestLostReviewerProofRequiresANonemptyOwner(t *testing.T) {
	r := newUnprovenReviewer(t)
	r.svc.StopReviewerLooks()
	older := r.generation()
	r.failRestore()

	for _, generation := range []string{older, ""} {
		done, err := r.svc.LookForReviewer(r.owner(), generation, true)
		if done || err != nil {
			t.Fatalf("look with prior generation %q: done=%v err=%v, want to wait for proof", generation, done, err)
		}
		r.await(domain.TurnStateRunning)
	}

	r.proven.Store(true)
	if done, err := r.svc.LookForReviewer(r.owner(), older, true); !done || err != nil {
		t.Fatalf("look after fresh proof: done=%v err=%v", done, err)
	}
	r.await(domain.TurnStateFailed)
}

func TestTheServiceStopsLookingForALostReviewer(t *testing.T) {
	const running, failed = domain.TurnStateRunning, domain.TurnStateFailed
	for name, tc := range map[string]struct {
		end   func(r *unprovenReviewer)
		want  []domain.TurnState
		stops int32
	}{
		"once its next agent works": {
			end:  func(r *unprovenReviewer) { r.work(r.owner()) },
			want: []domain.TurnState{failed, running},
		},
		"once its turn is closed": {
			end: func(r *unprovenReviewer) {
				conversation, err := r.st.ConversationForReview(context.Background(), lostReview)
				if err != nil {
					r.t.Fatal(err)
				}
				if _, err := r.st.CleanupOwnedReviewControllerWork(context.Background(), lostReview, conversation.ID, r.generation(), time.Now().UTC()); err != nil {
					r.t.Fatal(err)
				}
			},
			want: []domain.TurnState{failed},
		},
		"once a stop proves its agent gone": {
			end: func(r *unprovenReviewer) {
				r.stopErr = errOnlyHostExited
				if err := r.svc.StopForOwner(context.Background(), r.owner()); err != nil {
					r.t.Fatal(err)
				}
			},
			want:  []domain.TurnState{failed},
			stops: 1,
		},
		"once the service stops": {
			end:  func(r *unprovenReviewer) { r.svc.StopAll(context.Background()) },
			want: []domain.TurnState{running},
		},
		"once the app quits": {
			end: func(r *unprovenReviewer) {
				if err := r.svc.TerminateAll(context.Background()); err != nil {
					r.t.Fatal(err)
				}
			},
			want: []domain.TurnState{running},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newUnprovenReviewer(t)
			r.awaitLooks(2)

			tc.end(r)
			r.awaitNoLooks()

			r.await(tc.want...)
			if stops := r.stops.Load(); stops != tc.stops {
				t.Fatalf("hosts told to stop = %d, want %d", stops, tc.stops)
			}
			if got := r.warnings(); got != 1 {
				t.Fatalf("warnings = %d, want 1; log:\n%s", got, r.log)
			}
		})
	}
}

// A look for an older reviewer never closes the work of a newer one, even one
// whose host is gone too: that one has a look of its own.
func TestALookForAReviewerLeavesANewerOneAlone(t *testing.T) {
	const running, failed = domain.TurnStateRunning, domain.TurnStateFailed
	r := newUnprovenReviewer(t)
	older := r.generation()
	r.work(r.owner())
	r.await(failed, running)

	for _, proven := range []bool{false, true} {
		r.proven.Store(proven)
		done, err := r.svc.LookForReviewer(r.owner(), older, proven)
		if !done || err != nil {
			t.Fatalf("the look for the older reviewer, host gone %v: done=%v err=%v, want it to end", proven, done, err)
		}
		r.await(failed, running)
	}
	r.awaitNoLooks()
	r.await(failed, running)

	r.proven.Store(false)
	r.drop()
	r.svc.WaitForLostAgentChecks()
	r.awaitLooks(3)
	r.await(failed, running)
	r.proven.Store(true)
	r.await(failed, failed)
	r.awaitNoLooks()
	if stops := r.stops.Load(); stops != 0 {
		t.Fatalf("hosts told to stop = %d, want none", stops)
	}
}

// failRestore starts the reviewer again on a host that does not answer. The
// review then has no owner of its chat, and its turn is still open.
func (r *unprovenReviewer) failRestore() {
	r.t.Helper()
	r.fail = true
	defer func() { r.fail = false }()
	if err := r.start(r.owner()); err == nil {
		r.t.Fatal("the reviewer started")
	}
	if got := r.generation(); got != "" {
		r.t.Fatalf("owner of the chat after the failed restore = %q, want none", got)
	}
	r.await(domain.TurnStateRunning)
}

// A failed restore leaves the review without an owner of its chat. The service
// still looks for the lost reviewer, and never closes a later one's work.
func TestTheServiceLooksForAReviewerThatWasNotRestored(t *testing.T) {
	const running, failed = domain.TurnStateRunning, domain.TurnStateFailed
	for name, lose := range map[string]func(r *unprovenReviewer){
		"its worker's end did not confirm that it is gone": func(r *unprovenReviewer) {
			r.svc.StopReviewerLooks()
			r.awaitNoLooks()
			r.failRestore()
			r.stopErr = context.DeadlineExceeded
			if err := r.svc.StopForOwner(context.Background(), r.owner()); err != nil {
				r.t.Fatal(err)
			}
		},
		"the restore failed during the looks": (*unprovenReviewer).failRestore,
	} {
		t.Run(name+", then its host ends", func(t *testing.T) {
			r := newUnprovenReviewer(t)
			lose(r)
			r.awaitLooks(3)
			r.await(running)

			r.proven.Store(true)

			r.await(failed)
			r.awaitNoLooks()
		})
		t.Run(name+", then a new one works", func(t *testing.T) {
			r := newUnprovenReviewer(t)
			lose(r)
			r.awaitLooks(3)

			r.work(r.owner())
			r.awaitNoLooks()

			r.proven.Store(true)
			if done, err := r.svc.LookForReviewer(r.owner(), "", true); !done || err != nil {
				t.Fatalf("the look for the lost reviewer: done=%v err=%v, want it to end", done, err)
			}
			r.await(failed, running)
		})
	}
}

// A reviewer asked for one review only is retired by the next listing. It keeps
// its turn until it is proven gone.
func TestARetiredReviewersTurnEndsOnLateProof(t *testing.T) {
	r := newUnprovenReviewer(t)
	retired, found, err := r.st.GetReviewByID(t.Context(), lostReview)
	if err != nil || !found {
		t.Fatalf("read the review: found=%v err=%v", found, err)
	}
	retired.IsArchived, retired.ControllerGeneration, retired.ReviewerActivityState = true, "", domain.ActivityExited
	if ok, err := r.st.RestoreReviewLaunchState(t.Context(), retired, time.Now().UTC()); err != nil || !ok {
		t.Fatalf("retire the reviewer: ok=%v err=%v", ok, err)
	}
	r.awaitLooks(3)
	r.await(domain.TurnStateRunning)

	r.proven.Store(true)

	r.await(domain.TurnStateFailed)
	r.awaitNoLooks()
}

// A look ends once the reviewer's chat is deleted with its worker.
func TestTheServiceStopsLookingOnceTheChatIsGone(t *testing.T) {
	for name, prepare := range map[string]func(r *unprovenReviewer){
		"its owner was the lost reviewer": func(*unprovenReviewer) {},
		"it had no owner":                 (*unprovenReviewer).failRestore,
	} {
		t.Run(name, func(t *testing.T) {
			r := newUnprovenReviewer(t)
			prepare(r)
			generation := r.generation()
			r.awaitLooks(3)
			worker, _, err := r.st.GetSession(t.Context(), testSession)
			if err != nil {
				t.Fatal(err)
			}
			worker.IsTerminated = true
			if err := r.st.UpdateSession(t.Context(), worker); err != nil {
				t.Fatal(err)
			}
			if deleted, err := r.st.DeleteTerminatedSession(t.Context(), testSession); err != nil || !deleted {
				t.Fatalf("delete the worker: deleted=%v err=%v", deleted, err)
			}
			if _, err := r.st.ConversationForReview(t.Context(), lostReview); !errors.Is(err, domain.ErrNoConversation) {
				t.Fatalf("read the deleted chat: %v", err)
			}

			r.awaitNoLooks()

			if done, err := r.svc.LookForReviewer(r.owner(), generation, false); !done || err != nil {
				t.Fatalf("a look without a chat: done=%v err=%v, want it to end", done, err)
			}
		})
	}
}

// A stop closes the turn of a reviewer it is not connected to on proof of its
// own, and otherwise leaves the turn to a later look.
func TestStoppingALostReviewer(t *testing.T) {
	for name, tc := range map[string]struct {
		stopErr error
		want    domain.TurnState
	}{
		"its host was killed and its agent is gone": {stopErr: errOnlyHostExited, want: domain.TurnStateFailed},
		"its agent may still work":                  {stopErr: errors.New("its agent is not proven gone"), want: domain.TurnStateRunning},
		"the stop proves nothing":                   {want: domain.TurnStateRunning},
	} {
		t.Run(name, func(t *testing.T) {
			r := newUnprovenReviewer(t)
			r.stopErr = tc.stopErr
			if err := r.svc.StopForOwner(context.Background(), r.owner()); err != nil {
				t.Fatal(err)
			}
			r.await(tc.want)
			if tc.want.Terminal() {
				return
			}
			r.awaitLooks(3)
			r.await(tc.want)
			r.proven.Store(true)
			r.await(domain.TurnStateFailed)
			r.awaitNoLooks()
			if stops := r.stops.Load(); stops != 1 {
				t.Fatalf("hosts told to stop = %d, want only the one asked for", stops)
			}
		})
	}
}

// A host that hangs can use up all the time its stop has. The turn is still
// closed on proof, and without proof the look still starts.
func TestStoppingALostReviewerOutlivesTheStop(t *testing.T) {
	for name, tc := range map[string]struct {
		stopErr error
		want    domain.TurnState
	}{
		"its agent is gone":        {stopErr: errOnlyHostExited, want: domain.TurnStateFailed},
		"its agent may still work": {stopErr: context.Canceled, want: domain.TurnStateRunning},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLostReviewer(t)
			var proven atomic.Bool
			r.svc.SetReviewerLookInterval(time.Millisecond)
			r.svc.SetLostAgentCheck(func(domain.SessionID) bool { return proven.Load() })
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r.stopErr, r.onStop = tc.stopErr, cancel
			r.drop()
			r.svc.WaitForLostAgentChecks()
			r.svc.StopReviewerLooks()

			if err := r.svc.StopForOwner(ctx, r.owner()); err != nil {
				t.Fatal(err)
			}

			if ctx.Err() == nil {
				t.Fatal("the stop left its context alive")
			}
			r.await(tc.want)
			proven.Store(true)
			r.await(domain.TurnStateFailed)
			r.svc.WaitForReviewerLooks()
		})
	}
}
