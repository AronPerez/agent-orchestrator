//go:build !windows

package acp

import (
	"context"
	"fmt"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
	"github.com/aoagents/agent-orchestrator/backend/internal/review"
)

// hungReviewer is a connected reviewer in the middle of its turn whose host has
// stopped answering, while its agent lives.
type hungReviewer struct {
	*reviewedChat
	host, agent int
	// disconnect drops the service's connection to it, as a broken socket does.
	disconnect func()
}

func newHungReviewer(t *testing.T) *hungReviewer {
	t.Helper()
	r := &hungReviewer{}
	r.reviewedChat = newRequestedReview(t, func(h *hostedChat) {
		connect := h.connect
		h.connect = func(ctx context.Context, cfg persistenthost.Config) (*persistenthost.Transport, error) {
			reviewer := cfg.SessionID == "review-"+testReview
			if reviewer { // its agent outlives a killed host
				prepare := cfg.Prepare
				cfg.Prepare = func(ctx context.Context) (persistenthost.PreparedProvider, error) {
					provider, err := prepare(ctx)
					provider.Argv = append([]string{"/bin/sh", "-c", `trap '' HUP; "$0" "$@"; exec sleep 600`}, provider.Argv...)
					return provider, err
				}
			}
			transport, err := connect(ctx, cfg)
			if err == nil && reviewer {
				r.disconnect = func() { _ = transport.Stdin.Close() }
			}
			return transport, err
		}
		h.stopHost = func(ctx context.Context, id domain.SessionID) error {
			return persistenthost.Shutdown(ctx, h.folder, string(id))
		}
		h.killedWithAgent = func(id domain.SessionID) bool { return persistenthost.KilledWithAgent(h.folder, string(id)) }
	})
	record := r.hostRecord()
	r.host, r.agent = record.pid("pid"), record.pid("providerPid")
	t.Cleanup(func() {
		_ = syscall.Kill(r.host, syscall.SIGKILL)
		_ = syscall.Kill(-r.agent, syscall.SIGKILL)
	})
	r.signal(r.host, syscall.SIGSTOP)
	return r
}

func (r *hungReviewer) signal(pid int, sig syscall.Signal) {
	r.t.Helper()
	if err := syscall.Kill(pid, sig); err != nil {
		r.t.Fatal(err)
	}
}

func (r *hungReviewer) wantAlive() {
	r.t.Helper()
	if processalive.Exited(r.host) || processalive.Exited(r.agent) {
		r.t.Fatal("the host or the agent is gone, so this proves nothing")
	}
}

func (r *hungReviewer) chatOwner() string {
	r.t.Helper()
	row, found, err := r.st.GetReviewByID(r.t.Context(), testReview)
	if err != nil || !found {
		r.t.Fatalf("read the review: found=%v err=%v", found, err)
	}
	return row.ControllerGeneration
}

// failPass ends the reviewer's pass, so that a new review can replace the reviewer.
func (r *hungReviewer) failPass() {
	r.t.Helper()
	active, err := r.st.ListActiveReviewRunsBySession(r.t.Context(), r.session)
	if err != nil || len(active) != 1 {
		r.t.Fatalf("active passes = %v, %v, want one", active, err)
	}
	ended := time.Now().UTC()
	if moved, err := r.st.TransitionReviewRun(r.t.Context(), active[0].ID, []domain.ReviewRunStatus{active[0].Status},
		domain.ReviewRunFailed, domain.ReviewRunPatch{EndedAt: &ended}); err != nil || !moved {
		r.t.Fatalf("fail the pass: moved=%v err=%v", moved, err)
	}
}

// The connection to a reviewer is lost without proof that its agent is gone,
// its worker is ended, and the service restarts.
func TestAServiceStartFindsTheReviewerOfAnEndedWorker(t *testing.T) {
	for name, gone := range map[string]bool{"its agent is gone": true, "its agent may still work": false} {
		t.Run(name, func(t *testing.T) {
			r := newHungReviewer(t)
			r.disconnect()
			eventually(t, "the service kept the connection", func() bool { return !r.svc.HasLiveControllerForOwner(r.owner()) })
			if _, err := r.engine().TerminateReviewer(t.Context(), r.session, ""); err != nil {
				t.Fatal(err)
			}
			r.wantAlive()
			r.expectReview("once its worker ended", domain.TurnStateRunning, "The change", domain.ActivityStatusRunning)
			if r.chatOwner() == "" {
				t.Fatal("the chat has no owner, so the search finds it anyway")
			}
			worker, _, err := r.st.GetSession(t.Context(), r.session)
			if err != nil {
				t.Fatal(err)
			}
			worker.IsTerminated = true
			if err := r.st.UpdateSession(t.Context(), worker); err != nil {
				t.Fatal(err)
			}
			r.svc.StopAll(t.Context())
			if gone {
				r.signal(r.host, syscall.SIGCONT)
				eventually(t, "the host never acted on the stop", func() bool { return r.hostGone(r.reviewer.session) })
			}

			if err := r.tryStart(); err != nil {
				t.Logf("the ended worker's own chat did not start: %v", err)
			}
			if err := r.engine().RecoverChatReviewers(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := r.svc.LookForReleasedReviewers(t.Context()); err != nil {
				t.Fatal(err)
			}

			if gone {
				r.expectReview("after the service start", domain.TurnStateFailed, "The change", domain.ActivityStatusFailed)
				return
			}
			r.wantAlive()
			r.expectReview("after the service start", domain.TurnStateRunning, "The change", domain.ActivityStatusRunning)
		})
	}
}

// A reviewer was archived while its host hung, and then its host was killed. A chat
// whose host was killed is refused another agent until the computer restarts.
func TestAServiceStartFindsAnArchivedReviewerThatWasKilled(t *testing.T) {
	for name, tc := range map[string]struct {
		agentToo bool
		turn     domain.TurnState
		tool     domain.ActivityStatus
	}{
		"together with its agent": {agentToo: true, turn: domain.TurnStateFailed, tool: domain.ActivityStatusFailed},
		"without its agent":       {turn: domain.TurnStateRunning, tool: domain.ActivityStatusRunning},
	} {
		t.Run(name, func(t *testing.T) {
			r := newHungReviewer(t)
			r.disconnect()
			eventually(t, "the service kept the connection", func() bool { return !r.svc.HasLiveControllerForOwner(r.owner()) })
			if err := r.engine().ArchiveReviewer(t.Context(), r.session); err != nil {
				t.Fatal(err)
			}
			r.wantAlive()
			r.expectReview("once archived", domain.TurnStateRunning, "The change", domain.ActivityStatusRunning)
			r.stop()
			r.signal(r.host, syscall.SIGKILL)
			if tc.agentToo {
				r.signal(-r.agent, syscall.SIGKILL)
			}
			eventually(t, "a killed process still runs", func() bool {
				return processalive.Exited(r.host) && processalive.Exited(r.agent) == tc.agentToo
			})

			r.start()
			if err := r.engine().RecoverChatReviewers(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := r.svc.LookForReleasedReviewers(t.Context()); err != nil {
				t.Fatal(err)
			}

			if processalive.Exited(r.agent) != tc.agentToo {
				t.Fatal("the agent did not outlive its host, so this proves nothing")
			}
			r.expectReview("after the service start", tc.turn, "The change", tc.tool)
			if r.hostGone(r.reviewer.session) {
				t.Fatal("the chat may start another agent, so this is not a killed host")
			}
		})
	}
}

// The service is still connected when the host hangs. Its stop is then no proof that
// the agent is gone.
func TestStoppingAConnectedReviewerWhoseHostHangsKeepsItsTurn(t *testing.T) {
	for name, stop := range map[string]func(r *hungReviewer) error{
		"the reviewer is archived": func(r *hungReviewer) error {
			return r.engine().ArchiveReviewer(r.t.Context(), r.session)
		},
		"its worker is ended": func(r *hungReviewer) error {
			_, err := r.engine().TerminateReviewer(r.t.Context(), r.session, "")
			return err
		},
		"a review with other settings replaces it": func(r *hungReviewer) error {
			r.failPass()
			_, err := r.engine().TriggerWithOptions(r.t.Context(), r.session, review.TriggerOptions{Config: domain.AgentConfig{Model: "another-model"}})
			if err == nil {
				return errors.New("the new reviewer started beside the old one")
			}
			r.t.Logf("the new review was refused: %v", err)
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newHungReviewer(t)
			if err := stop(r); err != nil {
				t.Errorf("the request failed: %v", err)
			}
			r.wantAlive()
			r.expectReview("while its agent lives", domain.TurnStateRunning, "The change", domain.ActivityStatusRunning)
		})
	}
}

// What the agent had already sent when its reviewer is stopped is saved first.
func TestStoppingAReviewerKeepsTheTextItAlreadySent(t *testing.T) {
	chat := newReviewedChat(t, func(h *hostedChat) {
		h.stopHost = func(ctx context.Context, id domain.SessionID) error {
			return persistenthost.Shutdown(ctx, h.folder, string(id))
		}
	})
	chat.reviewer.writeUpdate(namedText("review-message", holdReader))
	select {
	case <-chat.held:
	case <-time.After(10 * time.Second):
		t.Fatal("the service did not read the reviewer's output")
	}
	want := "The change" + holdReader
	for i := range 2 * eventBuffer {
		text := fmt.Sprintf(" %d", i)
		want += text
		chat.reviewer.writeUpdate(namedText("review-message", text))
	}
	time.Sleep(200 * time.Millisecond) // the agent's writes reach the socket
	stopped := make(chan error, 1)
	go func() { stopped <- chat.svc.StopForOwner(context.Background(), chat.owner()) }()
	time.Sleep(20 * time.Millisecond) // the stop is under way
	close(chat.release)
	if err := <-stopped; err != nil {
		t.Fatal(err)
	}

	state, got, _ := chat.review()
	if state != domain.TurnStateFailed || got != want {
		t.Fatalf("the turn is %s with %d bytes of text, want failed with all %d", state, len(got), len(want))
	}
}
