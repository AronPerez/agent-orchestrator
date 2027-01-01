package chat_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/review"
)

// hostedAgent works on a host of its own. Like the real drivers it reports its turn
// interrupted when it is terminated, whether or not that host has ended.
type hostedAgent struct{ *fakeConversation }

func (hostedAgent) PreservesProviderOnClose() bool { return true }

func (c hostedAgent) Terminate() error {
	c.mu.Lock()
	turn := c.turnSeq
	c.mu.Unlock()
	c.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: fmt.Sprintf("provider-turn-%d", turn), TurnState: domain.TurnStateInterrupted})
	return c.Close()
}

// newConnectedReviewer is a reviewer on a host, connected and in the middle of its turn.
func newConnectedReviewer(t *testing.T) *unprovenReviewer {
	t.Helper()
	r := &unprovenReviewer{lostReviewer: newLostReviewer(t, func(r *lostReviewer) {
		r.agent = func(conv *fakeConversation) ports.ChatConversation { return hostedAgent{conv} }
	})}
	r.lookQuickly()
	return r
}

// A stop of a connected reviewer closes its turn on proof only. Without proof it fails,
// so that a cancel or a new review does not take the reviewer for stopped. Its worker
// ends all the same.
func TestStoppingAConnectedReviewer(t *testing.T) {
	const running, failed = domain.TurnStateRunning, domain.TurnStateFailed
	noAnswer := errors.New("no answer")
	for name, tc := range map[string]struct {
		stopErr error
		gone    bool
		want    domain.TurnState
		ends    bool
		err     error
	}{
		"its host ends": {gone: true, want: failed},
		"its host was killed and its agent is gone": {stopErr: errOnlyHostExited, want: failed},
		"its host does not answer":                  {stopErr: noAnswer, want: running, err: noAnswer},
		"its host does not answer when it is ended": {stopErr: noAnswer, want: running, ends: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newConnectedReviewer(t)
			r.stopErr = tc.stopErr
			r.proven.Store(tc.gone)

			stop := func() error { return r.svc.StopForOwner(t.Context(), r.owner()) }
			if tc.ends {
				stop = func() error { return r.svc.EndReviewChat(t.Context(), lostReview) }
			}
			if err := stop(); !errors.Is(err, tc.err) {
				t.Fatalf("the stop returned %v, want %v", err, tc.err)
			}

			r.await(tc.want)
			if r.svc.HasLiveControllerForOwner(r.owner()) || r.stops.Load() != 1 {
				t.Fatalf("still connected = %v, hosts told to stop = %d; want it disconnected and one", r.svc.HasLiveControllerForOwner(r.owner()), r.stops.Load())
			}
			if tc.want == running {
				r.awaitLooks(3)
				r.await(running)
				r.proven.Store(true)
			}
			r.await(failed)
			r.awaitNoLooks()
		})
	}
}

// The request can run out of time before the connection has ended. The turn is then
// still looked after, and the connection's end closes nothing.
func TestAConnectedReviewerWhoseStopTimesOut(t *testing.T) {
	const running, failed = domain.TurnStateRunning, domain.TurnStateFailed
	for name, retry := range map[string]bool{"once": false, "and is asked for again": true} {
		t.Run(name, func(t *testing.T) {
			r := newConnectedReviewer(t)
			r.stopErr = errors.New("no answer")
			release := make(chan struct{})
			endStream := sync.OnceFunc(func() { close(release) })
			t.Cleanup(endStream)
			r.conv.mu.Lock()
			r.conv.closeEventsRelease = release
			r.conv.mu.Unlock()
			ctrl, err := r.svc.ControllerForOwner(r.owner())
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
			defer cancel()

			if err := r.svc.StopForOwner(ctx, r.owner()); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the stop returned %v, want its deadline", err)
			}

			r.awaitLooks(3)
			r.await(running)
			endStream()
			ctrl.Wait()
			if retry {
				// The service may still hold the ended connection, and then says that it has no proof.
				if err := r.svc.StopForOwner(t.Context(), r.owner()); err != nil && !errors.Is(err, ports.ErrReviewerNotProvenGone) {
					t.Fatal(err)
				}
			}
			r.awaitLooks(3)
			r.await(running)
			r.proven.Store(true)
			r.await(failed)
			r.awaitNoLooks()
		})
	}
}

// The request can also end while the service still saves what the reviewer sent. The
// connection is let go of by then, so the host is told to stop all the same.
func TestStoppingAConnectedReviewerWhoseRequestEnds(t *testing.T) {
	const running, failed = domain.TurnStateRunning, domain.TurnStateFailed
	r := newConnectedReviewer(t)
	ctx, endRequest := context.WithCancel(t.Context())
	defer endRequest()
	r.conv.mu.Lock()
	r.conv.onClose = endRequest
	r.conv.mu.Unlock()

	if err := r.svc.StopForOwner(ctx, r.owner()); err == nil {
		t.Fatal("the stop succeeded without proof")
	}

	if ctx.Err() == nil || r.stops.Load() != 1 {
		t.Fatalf("the request ended = %v, hosts told to stop = %d; want it ended and one", ctx.Err() != nil, r.stops.Load())
	}
	r.awaitLooks(3)
	r.await(running)
	r.proven.Store(true)
	r.await(failed)
	r.awaitNoLooks()
}

// A cancel can come right after the connection dropped by itself, while the service
// still holds it. A host that does not answer then fails the stop, not the cancel: the
// looks close the turn once the agent is gone.
func TestCancellingAReviewerWhoseConnectionJustDropped(t *testing.T) {
	const running, failed = domain.TurnStateRunning, domain.TurnStateFailed
	r := newConnectedReviewer(t).underEngine(t, domain.ReviewRunFailed)
	r.stopErr = errors.New("no answer")
	// The event stream stays open, so the dropped connection is not let go of.
	r.conv.emit(lostConnection)
	for deadline := time.Now().Add(5 * time.Second); r.svc.HasLiveControllerForOwner(r.owner()); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the connection did not drop")
		}
	}
	if _, err := r.svc.ControllerForOwner(r.owner()); err != nil {
		t.Fatalf("the service let go of the connection: %v", err)
	}

	if _, err := r.engine.Cancel(t.Context(), testSession); err != nil {
		t.Fatalf("the cancel returned %v", err)
	}

	if r.stops.Load() != 1 {
		t.Fatalf("hosts told to stop = %d, want one", r.stops.Load())
	}
	r.awaitLooks(3)
	r.await(running)
	r.proven.Store(true)
	r.await(failed)
	r.awaitNoLooks()
}

// A quit does not wait for proof. The next service start takes the turn over.
func TestAServiceStartFindsAReviewerThatAQuitDidNotStop(t *testing.T) {
	for name, ended := range map[string]bool{"its worker goes on": false, "its worker has ended": true} {
		t.Run(name, func(t *testing.T) {
			r := newConnectedReviewer(t)
			r.stopErr = errors.New("no answer")
			if err := r.svc.TerminateAll(t.Context()); !errors.Is(err, r.stopErr) {
				t.Fatalf("the quit returned %v, want %v", err, r.stopErr)
			}
			r.await(domain.TurnStateRunning)
			if got := r.warnings(); got != 1 {
				t.Fatalf("the quit logged %d reviewers not proven gone, want one; log:\n%s", got, r.log)
			}
			r.endWorker(ended)
			r.restart()

			if !ended {
				r.failRestore()
			}
			if err := r.svc.LookForReleasedReviewers(t.Context()); err != nil {
				t.Fatal(err)
			}

			r.awaitLooks(3)
			r.await(domain.TurnStateRunning)
			r.proven.Store(true)
			r.await(domain.TurnStateFailed)
			r.awaitNoLooks()
		})
	}
}

// Without a way to prove that an agent is gone, a stop closes the turn as it always did.
func TestStoppingAConnectedReviewerWithoutProof(t *testing.T) {
	r := newConnectedReviewer(t)
	r.svc.SetLostAgentCheck(nil)
	if err := r.svc.StopForOwner(t.Context(), r.owner()); err != nil {
		t.Fatal(err)
	}
	r.await(domain.TurnStateInterrupted)
}

// A reviewer that ends with its connection has no host to stop.
func TestStoppingAConnectedReviewerThatHasNoHost(t *testing.T) {
	r := &unprovenReviewer{lostReviewer: newLostReviewer(t)}
	r.lookQuickly()
	if err := r.svc.StopForOwner(t.Context(), r.owner()); err != nil {
		t.Fatal(err)
	}
	r.await(domain.TurnStateFailed)
	if got := r.stops.Load(); got != 0 {
		t.Fatalf("hosts told to stop = %d, want none", got)
	}
}

// endWorker records whether the reviewer's worker has ended.
func (r *unprovenReviewer) endWorker(ended bool) {
	r.t.Helper()
	worker, _, err := r.st.GetSession(context.Background(), testSession)
	if err != nil {
		r.t.Fatal(err)
	}
	worker.IsTerminated = ended
	if err := r.st.UpdateSession(context.Background(), worker); err != nil {
		r.t.Fatal(err)
	}
}

// The look for the reviewer of an ended worker leaves alone the reviewer that works
// again once that worker is restored.
func TestTheLookForAnEndedWorkersReviewerSparesItsNextOne(t *testing.T) {
	const running, failed = domain.TurnStateRunning, domain.TurnStateFailed
	r := newReplacedReviewer(t, domain.ReviewRunFailed)
	if _, err := r.engine.TerminateReviewer(t.Context(), testSession, ""); err != nil {
		t.Fatal(err)
	}
	if r.generation() == "" {
		t.Fatal("the chat has no owner, so the search finds it anyway")
	}
	r.endWorker(true)
	r.restart()
	if err := r.svc.LookForReleasedReviewers(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.awaitLooks(3)
	r.await(running)

	r.endWorker(false)
	if err := r.newChat(); err != nil {
		t.Fatal(err)
	}
	r.proven.Store(true)

	r.awaitNoLooks()
	r.await(failed, running)
}

// A cancel that has to stop the reviewer by force says so only once the agent is gone.
func TestAForcedStopOfAConnectedReviewer(t *testing.T) {
	for name, gone := range map[string]bool{"its host ends": true, "its host does not answer": false} {
		t.Run(name, func(t *testing.T) {
			r := newConnectedReviewer(t)
			r.proven.Store(gone)
			if !gone {
				r.stopErr = errors.New("no answer")
			}
			launcher := review.NewLauncher(codexReviewers{}, reviewerTerminals{}, t.TempDir(), review.WithReviewerChat(engineChats{r: &replacedReviewer{unprovenReviewer: r}}))

			confirmed, err := launcher.(interface {
				ForceStop(context.Context, string) (bool, error)
			}).ForceStop(t.Context(), domain.ReviewerChatHandlePrefix+lostReview)

			if confirmed != gone || !errors.Is(err, r.stopErr) {
				t.Fatalf("the forced stop is confirmed = %v, %v; want %v, %v", confirmed, err, gone, r.stopErr)
			}
		})
	}
}
