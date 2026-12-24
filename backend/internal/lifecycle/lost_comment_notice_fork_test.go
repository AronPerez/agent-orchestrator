package lifecycle

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// commentNoticeFixture is a Chat worker whose PR has one unresolved review
// comment, wired as the daemon wires it: items are batched and parked in Chat.
type commentNoticeFixture struct {
	t     *testing.T
	m     *Manager
	st    *chatNoticeStore
	relay *chatRelay
	// sendErr is returned by the next sends, after the relay took the message,
	// or without Chat keeping it when unrecorded is set.
	sendErr    error
	unrecorded bool
}

// Send is the relay, failing with sendErr when that is set.
func (f *commentNoticeFixture) Send(ctx context.Context, id domain.SessionID, msg string) error {
	if err := f.relay.Send(ctx, id, msg); err != nil {
		return err
	}
	if f.unrecorded {
		delete(f.st.turns, f.relay.ids[len(f.relay.ids)-1])
	}
	return f.sendErr
}

var unchangedPR = ports.PRObservation{Fetched: true, URL: donePR}

func newCommentNoticeFixture(t *testing.T) *commentNoticeFixture {
	t.Helper()
	_, st, relay, _ := newChatNoticeManager(t, domain.TurnStateQueued)
	st.runs = nil
	st.comments[donePR] = changesRequestedComments()[:1]
	f := &commentNoticeFixture{t: t, st: st, relay: relay}
	f.restart()
	t.Cleanup(f.stopRetryTimers)
	return f
}

// stopRetryTimers ends the Manager's pending flushes. One left armed would fire
// during a later test and use the unguarded fake store.
func (f *commentNoticeFixture) stopRetryTimers() {
	if f.m == nil {
		return
	}
	f.m.batch.mu.Lock()
	defer f.m.batch.mu.Unlock()
	for _, sb := range f.m.batch.sessions {
		if sb.timer != nil {
			sb.timer.Stop()
		}
	}
}

// restart replaces the Manager: everything it held in memory is gone.
func (f *commentNoticeFixture) restart() {
	f.stopRetryTimers()
	f.m = New(f.st, f)
	f.m.SetBatchWindow(time.Hour) // flush runs it, not the timer
	f.m.SetChatQueue(&fakeChatQueue{})
}

func (f *commentNoticeFixture) apply() {
	f.t.Helper()
	if err := f.m.ApplyPRObservation(ctx, "w-1", unchangedPR); err != nil {
		f.t.Fatal(err)
	}
	f.flush()
}

func (f *commentNoticeFixture) flush() {
	f.t.Helper()
	if err := f.m.flushFeedback(ctx, "w-1"); err != nil {
		f.t.Fatal(err)
	}
}

// poll is what keeps running while the PR does not change: the observer hands
// it to the lifecycle only while a notice about it is owed, and the batch
// flushes what it still holds.
func (f *commentNoticeFixture) poll() {
	f.t.Helper()
	for range 3 {
		if f.m.OwesNotice(ctx, donePR) {
			f.apply()
		}
		f.flush()
	}
}

// loseTurn closes the newest queued turn before the agent read it.
func (f *commentNoticeFixture) loseTurn() {
	id := f.relay.ids[len(f.relay.ids)-1]
	f.st.turns[id], f.st.errs[id] = domain.TurnStateFailed, "controller ended before the turn completed"
}

func (f *commentNoticeFixture) setActivity(state domain.ActivityState) {
	rec := f.st.sessions["w-1"]
	rec.Activity.State = state
	f.st.sessions["w-1"] = rec
}

func (f *commentNoticeFixture) wantSends(n int, why string) {
	f.t.Helper()
	if len(f.relay.ids) != n {
		f.t.Fatalf("%s: sends = %d %v, want %d", why, len(f.relay.ids), f.relay.ids, n)
	}
}

func TestLostCommentNoticeIsSentAgainForAnUnchangedPR(t *testing.T) {
	for _, tc := range []struct {
		name string
		lose func(f *commentNoticeFixture)
	}{
		{"with the same daemon", func(f *commentNoticeFixture) { f.loseTurn() }},
		{"after a daemon restart", func(f *commentNoticeFixture) {
			f.loseTurn()
			f.restart()
		}},
		{"after the agent exited and came back", func(f *commentNoticeFixture) {
			f.setActivity(domain.ActivityExited)
			f.loseTurn()
			f.flush()
			f.setActivity(domain.ActivityIdle)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommentNoticeFixture(t)
			f.apply()
			f.wantSends(1, "queued")
			tc.lose(f)
			f.poll()
			f.wantSends(2, "lost")
			if f.relay.ids[0] == f.relay.ids[1] {
				t.Fatalf("a resend needs its own message id: %v", f.relay.ids)
			}
		})
	}
}

func (f *commentNoticeFixture) wantSettled(why string) {
	f.t.Helper()
	if f.m.OwesNotice(ctx, donePR) {
		f.t.Fatalf("%s: the PR is still handed back every poll", why)
	}
}

func TestLostCommentNoticeGivesUp(t *testing.T) {
	f := newCommentNoticeFixture(t)
	f.apply()
	for range reviewMaxNudge + 2 {
		f.loseTurn()
		f.restart()
		f.poll()
	}
	f.wantSends(reviewMaxNudge, "every turn closed unread")
	f.wantSettled("gave up")
}

func TestReceivedCommentNoticeIsNotSentAgain(t *testing.T) {
	for _, tc := range []struct {
		name    string
		state   domain.TurnState
		started bool
		// terminal moves the session to its terminal before anyone looks.
		terminal bool
	}{
		{name: "completed", state: domain.TurnStateCompleted},
		{name: "failed after it started", state: domain.TurnStateFailed, started: true},
		{name: "cancelled by the user or a quit", state: domain.TurnStateCancelled},
		{name: "read in chat, then moved to the terminal", state: domain.TurnStateCompleted, terminal: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newCommentNoticeFixture(t)
			f.apply()
			f.st.turns[f.relay.ids[0]], f.st.started[f.relay.ids[0]] = tc.state, tc.started
			if tc.terminal {
				rec := f.st.sessions["w-1"]
				rec.Mode = domain.SessionModeTUI
				f.st.sessions["w-1"] = rec
			}
			f.restart()
			f.poll()
			f.wantSends(1, tc.name)
			f.wantSettled(tc.name)
		})
	}
}

func TestLostCommentNoticeIsNotSentOnceTheThreadIsResolved(t *testing.T) {
	f := newCommentNoticeFixture(t)
	f.apply()
	f.loseTurn()
	f.st.comments[donePR][0].Resolved = true
	f.restart()
	f.poll()
	f.wantSends(1, "resolved")
	f.wantSettled("resolved")
}

// applyFailing is apply while the relay reports an error.
func (f *commentNoticeFixture) applyFailing() {
	f.t.Helper()
	f.sendErr = errors.New("relay failed")
	if err := f.m.ApplyPRObservation(ctx, "w-1", unchangedPR); err != nil {
		f.t.Fatal(err)
	}
	if err := f.m.flushFeedback(ctx, "w-1"); !errors.Is(err, f.sendErr) {
		f.t.Fatalf("flush = %v, want the relay's error", err)
	}
	f.sendErr, f.unrecorded = nil, false
}

// A relay can report an error after Chat already took the message.
func TestCommentNoticeWhoseSendFailedIsStillOwed(t *testing.T) {
	t.Run("still waiting in Chat", func(t *testing.T) {
		f := newCommentNoticeFixture(t)
		f.applyFailing()
		f.restart()
		f.poll()
		f.wantSends(1, "waiting")
		f.loseTurn()
		f.poll()
		f.wantSends(2, "lost")
	})
	t.Run("closed before the agent read it", func(t *testing.T) {
		f := newCommentNoticeFixture(t)
		f.relay.state = domain.TurnStateFailed
		f.applyFailing()
		f.relay.state = domain.TurnStateQueued
		f.restart()
		f.poll()
		f.wantSends(2, "closed")
	})
	t.Run("never recorded", func(t *testing.T) {
		f := newCommentNoticeFixture(t)
		f.unrecorded = true
		f.applyFailing()
		f.restart()
		f.poll()
		f.wantSends(2, "not recorded")
	})
	t.Run("gives up", func(t *testing.T) {
		f := newCommentNoticeFixture(t)
		for range reviewMaxNudge {
			f.unrecorded = true
			f.applyFailing()
			f.restart()
		}
		f.poll()
		f.wantSends(reviewMaxNudge, "every send failed")
		f.wantSettled("gave up")
	})
}
