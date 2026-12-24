package lifecycle

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// lostNotices are the PR notices that are queued in Chat and were counted as
// delivered at once, each with an observation that shows its condition and one
// that no longer does.
var lostNotices = []struct {
	name          string
	observe, gone ports.PRObservation
}{
	{
		"CI failure",
		ports.PRObservation{Fetched: true, URL: donePR, CI: domain.CIFailing,
			Checks: []ports.PRCheckObservation{{Name: "build", CommitHash: "c1", Status: domain.PRCheckFailed, LogTail: "boom"}}},
		ports.PRObservation{Fetched: true, URL: donePR, CI: domain.CIPassing},
	},
	{
		"merge conflict",
		ports.PRObservation{Fetched: true, URL: donePR, Mergeability: domain.MergeConflicting},
		ports.PRObservation{Fetched: true, URL: donePR, Mergeability: domain.MergeMergeable},
	},
	{
		"top-level review",
		ports.PRObservation{Fetched: true, URL: donePR, Review: domain.ReviewChangesRequest},
		ports.PRObservation{Fetched: true, URL: donePR, Review: domain.ReviewApproved},
	},
}

type lostNoticeFixture struct {
	t     *testing.T
	m     *Manager
	st    *chatNoticeStore
	relay *chatRelay
}

func newLostNoticeFixture(t *testing.T) *lostNoticeFixture {
	t.Helper()
	m, st, relay, _ := newChatNoticeManager(t, domain.TurnStateQueued)
	st.runs = nil
	st.prs["w-1"] = []domain.PullRequest{{URL: donePR, SessionID: "w-1", AutoInjectCI: true}}
	review := observedReview("777")
	review.State, review.AutoInjectReview = domain.ReviewChangesRequest, true
	st.reviews[donePR] = []domain.PullRequestReview{review}
	return &lostNoticeFixture{t: t, m: m, st: st, relay: relay}
}

// observe applies o on a new Manager each time: the record of what is owed has
// to survive a restart, which is one of the things that closes a queued turn.
func (f *lostNoticeFixture) observe(o ports.PRObservation) {
	f.t.Helper()
	f.m = New(f.st, f.relay)
	if err := f.m.ApplyPRObservation(ctx, "w-1", o); err != nil {
		f.t.Fatal(err)
	}
}

// close ends the newest queued turn with state and failure.
func (f *lostNoticeFixture) close(state domain.TurnState, failure string) {
	id := f.relay.ids[len(f.relay.ids)-1]
	f.st.turns[id], f.st.errs[id] = state, failure
}

func (f *lostNoticeFixture) wantSends(n int, why string) {
	f.t.Helper()
	if len(f.relay.ids) != n {
		f.t.Fatalf("%s: sends = %d %v, want %d", why, len(f.relay.ids), f.relay.ids, n)
	}
}

func (f *lostNoticeFixture) wantOwed(want bool, why string) {
	f.t.Helper()
	if got := New(f.st, f.relay).OwesNotice(ctx, donePR); got != want {
		f.t.Fatalf("%s: OwesNotice = %v, want %v", why, got, want)
	}
}

func TestLostNoticeIsSentAgain(t *testing.T) {
	closes := []struct {
		name    string
		state   domain.TurnState
		failure string
	}{
		{"closed before delivery", domain.TurnStateFailed, domain.TurnErrorNeverDelivered},
		{"wake failed", domain.TurnStateFailed, "could not wake the agent: provider exited"},
		{"stopped", domain.TurnStateInterrupted, ""},
	}
	for _, tc := range lostNotices {
		for _, closed := range closes {
			t.Run(tc.name+" "+closed.name, func(t *testing.T) {
				f := newLostNoticeFixture(t)
				f.observe(tc.observe)
				f.observe(tc.observe)
				f.wantSends(1, "queued")
				f.wantOwed(true, "queued")

				f.close(closed.state, closed.failure)
				f.observe(tc.observe)
				f.wantSends(2, "lost")
				if f.relay.ids[0] == f.relay.ids[1] {
					t.Fatalf("a resend needs its own message id: %v", f.relay.ids)
				}

				f.close(domain.TurnStateCompleted, "")
				f.observe(tc.observe)
				f.observe(tc.observe)
				f.wantSends(2, "delivered")
				f.wantOwed(false, "delivered")
			})
		}
	}
}

// Anything that may have reached the agent, or was withdrawn, is not sent again.
func TestReceivedNoticeIsNotSentAgain(t *testing.T) {
	for _, tc := range []struct {
		name    string
		state   domain.TurnState
		failure string
		started bool
	}{
		{"running", domain.TurnStateRunning, "", false},
		{"failed after it started", domain.TurnStateFailed, "controller ended before the turn completed", true},
		{"stopped after it started", domain.TurnStateInterrupted, "", true},
		{"uncertain steer", domain.TurnStateFailed, "conversation: steer delivery uncertain", false},
		{"recovered", domain.TurnStateRecovered, "", false},
		{"removed by the user", domain.TurnStateCancelled, "", false},
	} {
		for _, notice := range lostNotices {
			t.Run(notice.name+" "+tc.name, func(t *testing.T) {
				f := newLostNoticeFixture(t)
				f.observe(notice.observe)
				f.close(tc.state, tc.failure)
				f.st.started[f.relay.ids[0]] = tc.started
				f.observe(notice.observe)
				f.observe(notice.observe)
				f.wantSends(1, tc.name)
				f.wantOwed(false, tc.name)
			})
		}
	}
}

func TestLostNoticeIsNotSentOnceItNoLongerHolds(t *testing.T) {
	for _, tc := range lostNotices {
		t.Run(tc.name, func(t *testing.T) {
			f := newLostNoticeFixture(t)
			f.observe(tc.observe)
			f.close(domain.TurnStateInterrupted, "")
			f.observe(tc.gone)
			f.wantSends(1, "gone")
			f.wantOwed(false, "gone")
			// The agent never heard of it, so its return is news.
			f.observe(tc.observe)
			f.wantSends(2, "back again")
		})
	}
}

// Every observation here is on a new Manager, so the count survives restarts.
func TestLostNoticeGivesUp(t *testing.T) {
	for _, tc := range lostNotices {
		t.Run(tc.name, func(t *testing.T) {
			f := newLostNoticeFixture(t)
			for range lostNoticeLimit + 2 {
				f.observe(tc.observe)
				f.close(domain.TurnStateFailed, domain.TurnErrorNeverDelivered)
			}
			f.wantSends(lostNoticeLimit, "every turn closed unread")
			f.wantOwed(false, "gave up")
		})
	}
}

// The tries belong to the failure: the same checks on the same commit, however
// their links and logs read. A push starts over and leaves the old one behind.
func TestLostNoticeTriesAreCountedPerFailure(t *testing.T) {
	f := newLostNoticeFixture(t)
	red := func(commit, detail string) ports.PRObservation {
		o := lostNotices[0].observe
		o.Checks = []ports.PRCheckObservation{{Name: "build", CommitHash: commit, Status: domain.PRCheckFailed, URL: "https://ci.invalid/" + detail, LogTail: detail}}
		return o
	}
	for i := range lostNoticeLimit {
		f.observe(red("c1", string(rune('a'+i))))
		f.wantSends(i+1, "same failure")
		f.close(domain.TurnStateInterrupted, "")
	}
	last := red("c1", string(rune('a'+lostNoticeLimit-1)))
	f.observe(last)
	f.wantSends(lostNoticeLimit, "the same failure has had its tries")
	f.wantOwed(false, "gave up")
	f.observe(red("c1", "reworded"))
	f.wantSends(lostNoticeLimit, "new wording is not a new failure")

	for i := range lostNoticeLimit {
		f.observe(red("c2", "x"))
		f.wantSends(lostNoticeLimit+i+1, "a new commit gets its own tries")
		f.close(domain.TurnStateInterrupted, "")
	}
	f.observe(red("c3", "x"))
	f.wantSends(2*lostNoticeLimit+1, "only the newest failure goes out")
}

// A session moved to its terminal gets the next notice there. The older Chat
// turn, found closed afterwards, must not send it again.
func TestNoticeSentToTheTerminalIsNoLongerOwed(t *testing.T) {
	for _, together := range []bool{false, true} {
		f := newLostNoticeFixture(t)
		red := lostNotices[0].observe
		f.observe(red)

		rec := f.st.sessions["w-1"]
		rec.Mode = domain.SessionModeTUI
		f.st.sessions["w-1"] = rec
		next := red
		next.Checks = []ports.PRCheckObservation{{Name: "build", CommitHash: "c2", Status: domain.PRCheckFailed, LogTail: "boom"}}
		if together {
			// Two items go out as one paste, on its own path.
			next.Mergeability = domain.MergeConflicting
		}
		f.observe(next)
		f.wantSends(2, "pasted")

		f.st.turns[f.relay.ids[0]] = domain.TurnStateInterrupted
		f.observe(next)
		f.wantSends(2, "the paste already reached the agent")
		f.wantOwed(false, "pasted")
	}
}

func TestReplacedReviewIsNotFollowedUp(t *testing.T) {
	f := newLostNoticeFixture(t)
	approval := f.st.reviews[donePR][0]
	approval.ID, approval.State = "778", domain.ReviewApproved
	approval.SubmittedAt = approval.SubmittedAt.Add(1)
	f.st.reviews[donePR] = append(f.st.reviews[donePR], approval)
	f.observe(lostNotices[2].observe)
	f.wantOwed(false, "Chat drops a replaced review before delivery")
}

func TestLostMovedNoticeIsSentAgain(t *testing.T) {
	const firstID = "pr-moved:1"
	setup := func(t *testing.T) (*lostNoticeFixture, *int) {
		t.Helper()
		f := newLostNoticeFixture(t)
		from := working("w-0")
		from.Mode = domain.SessionModeChat
		f.st.sessions["w-0"] = from
		f.st.turns[firstID] = domain.TurnStateQueued
		if err := f.m.TrackMovedNotice(ctx, donePR, "w-0", "w-1", firstID); err != nil {
			t.Fatal(err)
		}
		return f, new(int)
	}
	// The new owner's PR check is what looks at the old owner's notice.
	check := func(f *lostNoticeFixture, resends *int) {
		f.t.Helper()
		f.m = New(f.st, f.relay)
		f.m.SetPRMovedResender(func(ctx context.Context, from, to domain.SessionID, pr domain.PullRequest) {
			*resends++
			if from != "w-0" || to != "w-1" || pr.URL != donePR {
				f.t.Fatalf("resend from %s to %s for %s", from, to, pr.URL)
			}
			id := "pr-moved:again" + string(rune('0'+*resends))
			f.st.turns[id] = domain.TurnStateQueued
			f.relay.ids = append(f.relay.ids, id)
			if err := f.m.TrackMovedNotice(ctx, pr.URL, from, to, id); err != nil {
				f.t.Fatal(err)
			}
		})
		if err := f.m.ApplyPRObservation(ctx, "w-1", ports.PRObservation{Fetched: true, URL: donePR}); err != nil {
			f.t.Fatal(err)
		}
	}
	lose := func(f *lostNoticeFixture, id string) {
		f.st.turns[id], f.st.errs[id] = domain.TurnStateFailed, domain.TurnErrorNeverDelivered
	}

	t.Run("lost, sent again, then delivered", func(t *testing.T) {
		f, resends := setup(t)
		check(f, resends)
		lose(f, firstID)
		check(f, resends)
		check(f, resends)
		if *resends != 1 {
			t.Fatalf("resends = %d, want 1", *resends)
		}
		f.close(domain.TurnStateCompleted, "")
		check(f, resends)
		f.wantOwed(false, "delivered")
		if *resends != 1 {
			t.Fatalf("a delivered notice was resent: %d", *resends)
		}
	})

	t.Run("gives up", func(t *testing.T) {
		f, resends := setup(t)
		lose(f, firstID)
		for range lostNoticeLimit + 2 {
			check(f, resends)
			if *resends > 0 {
				lose(f, f.relay.ids[len(f.relay.ids)-1])
			}
		}
		if *resends != lostNoticeLimit-1 {
			t.Fatalf("resends = %d, want %d", *resends, lostNoticeLimit-1)
		}
		f.wantOwed(false, "gave up")
	})

	// A paste cannot be read back, so the sender records it with no message id.
	t.Run("pasted into the terminal, once", func(t *testing.T) {
		f, _ := setup(t)
		lose(f, firstID)
		from := f.st.sessions["w-0"]
		from.Mode = domain.SessionModeTUI
		f.st.sessions["w-0"] = from

		now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
		m := New(f.st, f.relay)
		m.clock = func() time.Time { return now }
		pastes := 0
		m.SetPRMovedResender(func(ctx context.Context, from, to domain.SessionID, pr domain.PullRequest) {
			pastes++
			if err := m.TrackMovedNotice(ctx, pr.URL, from, to, ""); err != nil {
				t.Fatal(err)
			}
		})
		for range 3 {
			if err := m.ApplyPRObservation(ctx, "w-1", ports.PRObservation{Fetched: true, URL: donePR}); err != nil {
				t.Fatal(err)
			}
			now = now.Add(movedResendWait)
		}
		if pastes != 1 {
			t.Fatalf("pastes = %d, want 1", pastes)
		}
		f.wantOwed(false, "pasted")
	})

	t.Run("tried again when the resend did not go out", func(t *testing.T) {
		f, _ := setup(t)
		lose(f, firstID)
		now := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
		m := New(f.st, f.relay)
		m.clock = func() time.Time { return now }
		tries := 0
		// This sender fails: it records nothing.
		m.SetPRMovedResender(func(context.Context, domain.SessionID, domain.SessionID, domain.PullRequest) { tries++ })
		observe := func(why string, want int) {
			t.Helper()
			if err := m.ApplyPRObservation(ctx, "w-1", ports.PRObservation{Fetched: true, URL: donePR}); err != nil {
				t.Fatal(err)
			}
			if tries != want {
				t.Fatalf("%s: tries = %d, want %d", why, tries, want)
			}
		}
		observe("lost", 1)
		observe("still being sent", 1)
		now = now.Add(movedResendWait)
		observe("never recorded", 2)
		now = now.Add(movedResendWait)
		observe("out of tries", lostNoticeLimit-1)
		f.wantOwed(false, "gave up")

		f, resends := setup(t)
		lose(f, firstID)
		m = New(f.st, f.relay)
		m.SetPRMovedResender(func(context.Context, domain.SessionID, domain.SessionID, domain.PullRequest) {})
		observe("lost", lostNoticeLimit-1)
		check(f, resends)
		if *resends != 1 {
			t.Fatalf("resends = %d, want 1 at once after a restart", *resends)
		}
	})

	t.Run("waits while the old owner's agent is exited", func(t *testing.T) {
		f, resends := setup(t)
		from := f.st.sessions["w-0"]
		from.Activity.State = domain.ActivityExited
		f.st.sessions["w-0"] = from
		lose(f, firstID)
		check(f, resends)
		f.wantOwed(true, "exited")
		from.Activity.State = domain.ActivityIdle
		f.st.sessions["w-0"] = from
		check(f, resends)
		if *resends != 1 {
			t.Fatalf("resends = %d, want 1 once the agent is back", *resends)
		}
	})

	for name, change := range map[string]func(*lostNoticeFixture){
		"the PR moved back": func(f *lostNoticeFixture) {
			f.st.prs["w-1"][0].SessionID = "w-0"
		},
		"the old owner ended": func(f *lostNoticeFixture) {
			from := f.st.sessions["w-0"]
			from.IsTerminated = true
			f.st.sessions["w-0"] = from
		},
	} {
		t.Run("not sent when "+name, func(t *testing.T) {
			f, resends := setup(t)
			lose(f, firstID)
			change(f)
			check(f, resends)
			if *resends != 0 {
				t.Fatalf("resends = %d, want 0", *resends)
			}
			f.wantOwed(false, name)
		})
	}
}
