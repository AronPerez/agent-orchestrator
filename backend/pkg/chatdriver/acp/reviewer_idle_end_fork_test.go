//go:build !windows

package acp

import (
	"context"
	"encoding/json"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/observe/reaper"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
	"github.com/aoagents/agent-orchestrator/backend/internal/review"
)

// idleReviewer finished its review an idle window ago, on the connection it was
// given it on.
type idleReviewer struct {
	*reviewedChat
	eng  *review.Engine
	reap *reaper.Reaper
	pid  int
	now  time.Time
}

func newIdleReviewer(t *testing.T) *idleReviewer {
	t.Helper()
	chat := newRequestedReview(t, func(h *hostedChat) {
		h.stopHost = func(ctx context.Context, id domain.SessionID) error {
			return persistenthost.Shutdown(ctx, h.folder, string(id))
		}
	})
	r := &idleReviewer{reviewedChat: chat}
	r.pid, _ = persistenthost.HostPID(chat.folder, string(chat.reviewer.session))
	r.now = time.Now().UTC()
	clock := func() time.Time { return r.now }
	if moved, err := chat.st.TransitionReviewRun(t.Context(), chat.runs()[0].ID, []domain.ReviewRunStatus{domain.ReviewRunRunning},
		domain.ReviewRunCompleted, domain.ReviewRunPatch{Verdict: domain.VerdictApproved, EndedAt: &r.now}); err != nil || !moved {
		t.Fatalf("submit the review: moved=%v err=%v", moved, err)
	}
	chat.reviewer.writeUpdate(finishedCommand("review-call"))
	chat.reviewer.endTurn()
	chat.waitForReview("once it has finished", domain.TurnStateCompleted, "The change", domain.ActivityStatusCompleted)
	conversation, err := chat.st.ConversationForReview(t.Context(), testReview)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the reviewer never became ready after its turn", func() bool {
		events, err := chat.st.ProviderEventsSince(t.Context(), conversation.ID, 0, -1)
		if err != nil {
			t.Fatal(err)
		}
		completed := false
		for _, event := range events {
			if event.Method == string(ports.ChatEventTurnCompleted) {
				completed = true
			}
			if completed && event.Method == string(ports.ChatEventControllerState) {
				var state ports.ChatEvent
				if err := json.Unmarshal([]byte(event.PayloadJson), &state); err != nil {
					t.Fatal(err)
				}
				return state.ControllerState == ports.ChatControllerReady
			}
		}
		return false
	})
	r.eng = chat.engine(func(d *review.Deps) { d.Clock = clock })
	r.reap = reaper.New(nil, chat.st, nil, reaper.Config{Clock: clock})
	r.reap.BindReviewers(r.eng)
	if err := r.reap.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.now = r.now.Add(31 * time.Minute)
	t.Cleanup(func() { _ = syscall.Kill(r.pid, syscall.SIGCONT) })
	return r
}

func (r *idleReviewer) signal(signal syscall.Signal) {
	r.t.Helper()
	if err := syscall.Kill(r.pid, signal); err != nil {
		r.t.Fatal(err)
	}
	if signal == syscall.SIGKILL {
		eventually(r.t, "the killed host still runs", func() bool { return processalive.Exited(r.pid) })
	}
}

// An idle stop that the reviewer's host never confirmed keeps nobody from ending the
// worker. It still keeps the reviewer from being archived or given a new review.
func TestAWorkerEndsAfterAnUnconfirmedIdleStop(t *testing.T) {
	for name, tc := range map[string]struct{ killed, asked bool }{
		"its host hangs":                            {},
		"its host hangs, a review was refused":      {asked: true},
		"its host was killed":                       {killed: true},
		"its host was killed, a review was refused": {killed: true, asked: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newIdleReviewer(t)
			r.signal(syscall.SIGSTOP)
			if err := r.reap.Tick(t.Context()); err == nil {
				t.Fatal("the idle stop of a hung host did not fail")
			}
			if tc.killed {
				r.signal(syscall.SIGKILL)
			}
			if tc.asked {
				again := review.TriggerOptions{Harness: r.runs()[0].Harness, Rerun: true}
				if result, err := r.eng.TriggerWithOptions(t.Context(), r.session, again); err == nil {
					t.Fatalf("a new review started: created=%v", result.Created)
				}
			}
			err := r.eng.ArchiveReviewer(t.Context(), r.session)
			if changed := err != nil && strings.Contains(err.Error(), "reviewer ownership changed during idle shutdown"); err == nil || changed != tc.asked {
				t.Fatalf("archive the reviewer: %v", err)
			}

			if _, err := r.eng.TerminateReviewer(t.Context(), r.session, "the worker ends"); err != nil {
				t.Fatalf("end the worker: %v", err)
			}
			if handle := r.storedHandle(); handle != "" {
				t.Fatalf("the reviewer is still recorded as %q", handle)
			}
			if !tc.killed && !processalive.Alive(r.pid) {
				t.Fatal("the hung host was killed")
			}
			r.expectReview("once its worker ended", domain.TurnStateCompleted, "The change", domain.ActivityStatusCompleted)
			runs := r.runs()
			if first := runs[len(runs)-1]; first.Status != domain.ReviewRunCompleted {
				t.Fatalf("the finished review is now %s", first.Status)
			}
		})
	}
}
