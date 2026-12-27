//go:build !windows

package acp

import (
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/review"
)

// newRequestedReview is a review that was requested from the engine, with the
// reviewer in the middle of its turn.
func newRequestedReview(t *testing.T) *reviewedChat {
	t.Helper()
	c := newWorkerToReview(t)
	now := time.Now().UTC()
	if err := c.st.WriteSCMObservation(t.Context(), domain.PullRequest{
		URL: "https://example.com/pull/1", SessionID: c.session, Number: 1, HeadSHA: "abc123", UpdatedAt: now, ObservedAt: now,
	}, nil, nil, nil, nil, ports.ReviewWritePreserve); err != nil {
		t.Fatal(err)
	}
	ids := []string{testReview}
	engine := c.engine(func(d *review.Deps) {
		d.NewID = func() string {
			if len(ids) == 0 {
				return uuid.NewString()
			}
			id := ids[0]
			ids = ids[1:]
			return id
		}
	})
	if _, err := engine.TriggerWithOptions(t.Context(), c.session, review.TriggerOptions{}); err != nil {
		t.Fatalf("request the review: %v", err)
	}
	c.reviewerWorks()
	return c
}

func (c *reviewedChat) expectRun(when string, want domain.ReviewRunStatus) {
	c.t.Helper()
	runs, err := c.st.ListReviewRunsBySession(c.t.Context(), c.session)
	if err != nil || len(runs) != 1 {
		c.t.Fatalf("read the review run: %+v, %v", runs, err)
	}
	if runs[0].Status != want {
		c.t.Fatalf("%s the review run is %s, want %s", when, runs[0].Status, want)
	}
}

// Cancelling, reconfiguring and replacing a reviewer reach one that a restart
// could not reconnect, as they reach one the service is connected to. Until the
// reaper's first pass, its run still counts as running.
func TestReviewActionsStopAReviewerThatWasNotRestored(t *testing.T) {
	for name, tc := range map[string]struct {
		act func(*failedRestore) error
		run domain.ReviewRunStatus
		// asks counts the requests to stop the reviewer's host.
		asks int
		// restarts is set when the action also starts the reviewer again.
		restarts bool
	}{
		"cancel": {
			act: func(c *failedRestore) error { _, err := c.engine.Cancel(c.t.Context(), c.session); return err },
			run: domain.ReviewRunCancelled, asks: 1,
		},
		"another model": {
			act: func(c *failedRestore) error {
				_, err := c.engine.SwitchReviewer(c.t.Context(), c.session, "", domain.AgentConfig{Model: "another-model"})
				return err
			},
			run: domain.ReviewRunFailed, asks: 1, restarts: true,
		},
		"another reviewer": {
			act: func(c *failedRestore) error {
				_, err := c.engine.SwitchReviewer(c.t.Context(), c.session, domain.ReviewerCodex, domain.AgentConfig{})
				return err
			},
			// The switch asks, and so does the listing that then retires the reviewer.
			run: domain.ReviewRunCancelled, asks: 2,
		},
	} {
		for host, answers := range map[string]bool{"host answers again": true, "host does not answer": false} {
			t.Run(name+", "+host, func(t *testing.T) {
				chat := failRestore(newRequestedReview(t), func(d *review.Deps) { d.AwaitBootPass = true })
				chat.expectRun("before the action", domain.ReviewRunRunning)
				state, command := domain.TurnStateRunning, domain.ActivityStatusRunning
				if answers {
					chat.signal(syscall.SIGCONT)
					state, command = domain.TurnStateFailed, domain.ActivityStatusFailed
				}
				chat.reviewer.agent = t.TempDir() // for an agent that starts from here on
				if err := tc.act(chat); (err != nil) != (tc.restarts && !answers) {
					t.Fatalf("the action returned %v", err)
				}
				if want := slices.Repeat([]domain.SessionID{"review-" + testReview}, tc.asks); !slices.Equal(*chat.stopped, want) {
					t.Fatalf("hosts told to stop = %q, want %q", *chat.stopped, want)
				}
				chat.expectReview("after the action", state, "The change", command)
				chat.expectRun("after the action", tc.run)
				if warned := strings.Contains(chat.log.String(), "level=WARN msg=\"reviewer not proven gone"); warned == answers {
					t.Fatalf("warned = %v, want %v; log:\n%s", warned, !answers, chat.log)
				}
				if live := chat.svc.HasLiveControllerForOwner(chat.owner()); live != (tc.restarts && answers) {
					t.Fatalf("the reviewer is connected = %v", live)
				}
				chat.expectAnswer("once its reviewer was stopped", domain.TurnStateRunning, "The build", true)
			})
		}
	}
}

// Cancelling never stops a connected reviewer, also when a restart lies in
// between and also while its handle is not stored. Without a stored handle the
// cancel does not interrupt it either.
func TestCancellingAReviewKeepsAConnectedReviewer(t *testing.T) {
	awaitsFirstPass := func(d *review.Deps) { d.AwaitBootPass = true }
	for name, reconnect := range map[string]func(*testing.T) (*reviewedChat, *review.Engine, *[]domain.SessionID){
		"reconnected by the restart": func(t *testing.T) (*reviewedChat, *review.Engine, *[]domain.SessionID) {
			chat := newRequestedReview(t)
			stopped := chat.detachReviewer()
			engine := chat.engine(awaitsFirstPass)
			if err := engine.RecoverChatReviewers(t.Context()); err != nil {
				t.Fatal(err)
			}
			return chat, engine, stopped
		},
		"without a stored handle": func(t *testing.T) (*reviewedChat, *review.Engine, *[]domain.SessionID) {
			chat := failRestore(newRequestedReview(t), awaitsFirstPass)
			chat.signal(syscall.SIGCONT)
			chat.startReviewer()
			return chat.reviewedChat, chat.engine, chat.stopped
		},
	} {
		t.Run(name, func(t *testing.T) {
			chat, engine, stopped := reconnect(t)
			if _, err := engine.Cancel(t.Context(), chat.session); err != nil {
				t.Fatal(err)
			}
			chat.expectRun("once cancelled", domain.ReviewRunCancelled)
			if !chat.svc.HasLiveControllerForOwner(chat.owner()) || chat.hostGone(chat.reviewer.session) || len(*stopped) != 0 {
				t.Fatalf("the cancel stopped a connected reviewer; hosts told to stop = %q", *stopped)
			}
			chat.expectReview("once cancelled", domain.TurnStateRunning, "The change", domain.ActivityStatusRunning)
			chat.expectAnswer("once its review was cancelled", domain.TurnStateRunning, "The build", true)
		})
	}
}
