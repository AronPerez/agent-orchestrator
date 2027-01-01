package chat_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
)

// idleReviewer is a reviewer that has finished the turn it was sent.
type idleReviewer struct {
	*unprovenReviewer
	hibernation *hibernationConversation
	release     chan struct{}
	releaseOnce sync.Once
}

func newIdleReviewer(t *testing.T, force bool) *idleReviewer {
	t.Helper()
	r := &idleReviewer{}
	r.unprovenReviewer = &unprovenReviewer{lostReviewer: newLostReviewer(t, func(l *lostReviewer) {
		if force {
			r.release = make(chan struct{})
			l.onProjected = func(method string) {
				if method == string(ports.ChatEventTurnCompleted) {
					<-r.release
				}
			}
		}
		l.agent = func(conv *fakeConversation) ports.ChatConversation {
			r.hibernation = &hibernationConversation{fakeConversation: conv}
			return r.hibernation
		}
	})}
	if force {
		t.Cleanup(func() { r.releaseOnce.Do(func() { close(r.release) }) })
	}
	r.svc.SetReviewerLookInterval(time.Millisecond)
	r.svc.SetLostAgentCheck(func(domain.SessionID) bool { r.looks.Add(1); return r.proven.Load() }, quickLooks...)
	r.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-11", TurnState: domain.TurnStateCompleted})
	r.await(domain.TurnStateCompleted)
	if force && chatsvc.ReviewerIdleForTest(r.svc, r.owner()) {
		t.Fatal("reviewer became idle before the held completion was released")
	}
	r.waitIdle()
	return r
}

func (r *idleReviewer) waitIdle() {
	r.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !chatsvc.ReviewerIdleForTest(r.svc, r.owner()) {
		if r.release != nil {
			r.releaseOnce.Do(func() { close(r.release) })
		}
		if time.Now().After(deadline) {
			r.t.Fatal("reviewer did not become idle after its turn completed")
		}
		time.Sleep(time.Millisecond)
	}
}

// sweep is an idle stop long after the reviewer's last pass.
func (r *idleReviewer) sweep() error {
	r.t.Helper()
	review, found, err := r.st.GetReviewByID(context.Background(), lostReview)
	if err != nil || !found {
		r.t.Fatalf("read the review: found=%v err=%v", found, err)
	}
	now := time.Now().UTC()
	return r.svc.StopIdleReviewChat(context.Background(), review, now.Add(time.Hour), now)
}

// From the moment a message is being sent until its turn has ended, a reviewer is
// not idle, however long ago its last pass was.
func TestAnIdleStopSkipsAReviewerThatIsSentWork(t *testing.T) {
	r := newIdleReviewer(t, false)
	swept := 0
	staysAt := func(moment string) {
		t.Helper()
		swept++
		if err := r.sweep(); err != nil || r.hibernation.calls.Load() != 0 {
			t.Errorf("%s: the reviewer was stopped %d times, err=%v", moment, r.hibernation.calls.Load(), err)
		}
	}
	r.onAppend = func(stored bool) {
		if stored {
			r.await(domain.TurnStateCompleted, domain.TurnStateQueued)
			staysAt("its turn is stored, the send still runs")
			return
		}
		staysAt("its turn is not stored yet")
	}
	r.conv.onSend = func(string) { staysAt("its agent is asked") }
	if _, err := r.svc.SendForOwner(context.Background(), r.owner(), ports.ChatUserMessage{Text: "more work"}); err != nil {
		t.Fatal(err)
	}
	staysAt("the send has returned")
	r.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-12"})
	r.await(domain.TurnStateCompleted, domain.TurnStateRunning)
	staysAt("its turn runs")
	if swept != 5 {
		t.Fatalf("swept at %d moments, want 5", swept)
	}
	r.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-12", TurnState: domain.TurnStateCompleted})
	r.await(domain.TurnStateCompleted, domain.TurnStateCompleted)
	r.waitIdle()
	if err := r.sweep(); err != nil || r.hibernation.calls.Load() != 1 {
		t.Fatalf("once its turn has ended: stopped %d times, err=%v; want once", r.hibernation.calls.Load(), err)
	}
}

// Ending the worker gets past an unconfirmed idle stop, but it is no proof that the
// reviewer's agent is gone: a turn that opened meanwhile ends only on that proof.
func TestEndingAReviewerWhoseIdleStopIsUnconfirmed(t *testing.T) {
	const completed, running, failed = domain.TurnStateCompleted, domain.TurnStateRunning, domain.TurnStateFailed
	for name, tc := range map[string]struct {
		stopErr error
		want    domain.TurnState
	}{
		"its host does not answer": {errors.New("no answer"), running},
		"its host was killed":      {errOnlyHostExited, failed},
	} {
		t.Run(name, func(t *testing.T) {
			r := newIdleReviewer(t, name == "its host was killed")
			r.stopErr, r.hibernation.shutdownErr = tc.stopErr, tc.stopErr
			if err := r.sweep(); !errors.Is(err, tc.stopErr) {
				t.Fatalf("the idle stop returned %v, want %v", err, tc.stopErr)
			}
			r.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "own-turn"})
			r.await(completed, running)
			_ = r.conv.Close()
			if err := r.svc.StopForOwner(t.Context(), r.owner()); !errors.Is(err, tc.stopErr) {
				t.Fatalf("a stop for another reason returned %v, want %v", err, tc.stopErr)
			}
			r.await(completed, running)

			if err := r.svc.EndReviewChat(t.Context(), lostReview); err != nil {
				t.Fatalf("end the reviewer: %v", err)
			}
			if tc.want == running {
				r.awaitLooks(2)
			}
			r.await(completed, tc.want)
			r.proven.Store(true)
			r.await(completed, failed)
		})
	}
}

// Without an idle stop, a worker's end stops its reviewer over the connection.
func TestEndingAConnectedReviewer(t *testing.T) {
	r := newLostReviewer(t)
	if err := r.svc.EndReviewChat(t.Context(), lostReview); err != nil {
		t.Fatal(err)
	}
	r.await(domain.TurnStateFailed)
	if stops := r.stops.Load(); stops != 0 {
		t.Fatalf("its host was asked to stop %d times past the connection, want never", stops)
	}
}
