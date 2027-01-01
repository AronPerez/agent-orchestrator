//go:build !windows

package acp

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/observe/reaper"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
	"github.com/aoagents/agent-orchestrator/backend/internal/review"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

// newRequestedReview is a review that was requested from the engine, with the
// reviewer in the middle of its turn.
func newRequestedReview(t *testing.T, options ...func(*hostedChat)) *reviewedChat {
	t.Helper()
	c, engine := prepareReview(t, options...)
	if _, err := engine.TriggerWithOptions(t.Context(), c.session, review.TriggerOptions{}); err != nil {
		t.Fatalf("request the review: %v", err)
	}
	c.reviewerWorks()
	return c
}

func prepareReview(t *testing.T, options ...func(*hostedChat)) (*reviewedChat, *review.Engine) {
	t.Helper()
	c := newWorkerToReview(t, options...)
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
	return c, engine
}

func (c *reviewedChat) cancelPass(engine *review.Engine, want domain.ReviewRunStatus) {
	c.t.Helper()
	active, err := c.st.ListActiveReviewRunsBySession(c.t.Context(), c.session)
	if err != nil || len(active) != 1 || active[0].Status != want {
		c.t.Fatalf("before cancel: active=%v, want %s, err=%v", active, want, err)
	}
	result, err := engine.Cancel(c.t.Context(), c.session)
	if err != nil || len(result.CancelledRuns) != 1 {
		c.t.Fatalf("cancel: runs=%v, err=%v", result.CancelledRuns, err)
	}
	run, ok, err := c.st.GetReviewRun(c.t.Context(), active[0].ID)
	if err != nil || !ok || run.Status != domain.ReviewRunCancelled || run.CancelledBy != domain.ReviewCancelledByUser {
		c.t.Fatalf("before releasing startup: run=%+v, err=%v", run, err)
	}
}

func (c *reviewedChat) cancelDuringStart(engine *review.Engine, resume bool) {
	t := c.t
	t.Helper()
	method, hold, turns := "session/new", "hold-new", 0
	if resume {
		method, hold, turns = "session/resume", "hold-resume", 1
	}
	if err := os.WriteFile(filepath.Join(c.reviewer.agent, hold), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := engine.TriggerWithOptions(ctx, c.session, review.TriggerOptions{Rerun: resume})
		done <- err
	}()
	eventually(t, "reviewer never requested "+method, func() bool {
		_, err := os.Stat(filepath.Join(c.reviewer.agent, "inbox"))
		return err == nil && len(c.reviewer.requestIDs(method)) == 1
	})
	c.cancelPass(engine, domain.ReviewRunLaunching)
	c.reviewer.write(map[string]any{"id": c.reviewer.requestIDs(method)[0], "result": map[string]string{"sessionId": "provider-session"}})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if handle := c.storedHandle(); handle != "" {
		t.Fatalf("cancelled review kept handle %q", handle)
	}
	conversation, err := c.st.ConversationForReview(t.Context(), testReview)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := c.st.LoadConversationSnapshot(t.Context(), conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	if prompts := len(c.reviewer.prompts()); prompts != 0 || len(snapshot.Turns) != turns {
		t.Fatalf("cancelled during %s: %d prompts, %d turns, want 0 prompts and %d turns", method, prompts, len(snapshot.Turns), turns)
	}
}

func TestCancelDuringFirstReviewLaunch(t *testing.T) {
	chat, engine := prepareReview(t)
	chat.cancelDuringStart(engine, false)
}

// latePrompts has every prompt reach the agent's host well after the service
// said the message was sent, as on a busy machine.
func latePrompts(h *hostedChat) {
	connect := h.connect
	h.connect = func(ctx context.Context, cfg persistenthost.Config) (*persistenthost.Transport, error) {
		transport, err := connect(ctx, cfg)
		if err == nil {
			transport.Stdin = latePromptWriter{transport.Stdin}
		}
		return transport, err
	}
}

type latePromptWriter struct{ io.WriteCloser }

func (w latePromptWriter) Write(frame []byte) (int, error) {
	if bytes.Contains(frame, []byte(`"`+acpsdk.AgentMethodSessionPrompt+`"`)) {
		time.Sleep(200 * time.Millisecond)
	}
	return w.WriteCloser.Write(frame)
}

func (w latePromptWriter) CloseWrite() error {
	return w.WriteCloser.(interface{ CloseWrite() error }).CloseWrite()
}

// The host keeps an agent's output for the next service only once it has the
// prompt. An agent that answers a prompt cannot write before that, so neither
// may the scripted one: a restart would lose the start of its message.
func TestScriptedTurnsKeepTheirStartWhenThePromptIsLate(t *testing.T) {
	t.Run("a worker", func(t *testing.T) {
		chat := newHostedTurn(t, latePrompts)
		chat.waitForPrompt(1)
		chat.stop()
		chat.start()
		chat.writeUpdate(namedText("message-1", " passed"))
		chat.endTurn()
		eventually(t, "the turn never ended", func() bool {
			state, _ := chat.answer()
			return state != domain.TurnStateRunning
		})
		chat.expectAnswer("once the turn ended", domain.TurnStateCompleted, "The build passed", false)
	})
	for name, begin := range map[string]func(*testing.T, ...func(*hostedChat)) *reviewedChat{
		"a reviewer":           newReviewedChat,
		"a requested reviewer": newRequestedReview,
	} {
		t.Run(name, func(t *testing.T) {
			chat := begin(t, latePrompts)
			chat.reviewer.waitForPrompt(1)
			chat.stop()
			chat.start()
			chat.startReviewer()
			chat.reviewer.writeUpdate(finishedCommand("review-call"))
			chat.reviewer.writeUpdate(namedText("review-message", " is fine."))
			chat.reviewer.endTurn()
			eventually(t, "the reviewer's turn never ended", func() bool {
				state, _, _ := chat.review()
				return state != domain.TurnStateRunning
			})
			chat.expectReview("once the turn ended", domain.TurnStateCompleted, "The change is fine.", domain.ActivityStatusCompleted)
		})
	}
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

func TestBootRecoveryOfSettledReviewer(t *testing.T) {
	for _, tc := range []struct {
		name         string
		stopped      bool
		turnEnded    bool
		inconclusive bool
	}{
		{name: "stopped", stopped: true, turnEnded: true},
		{name: "stopped with open turn", stopped: true},
		{name: "live", turnEnded: true},
		{name: "inconclusive probe", inconclusive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chat := newRequestedReview(t)
			ctx := t.Context()
			run := chat.runs()[0]
			ended := time.Now().UTC()
			moved, err := chat.st.TransitionReviewRun(ctx, run.ID, []domain.ReviewRunStatus{domain.ReviewRunRunning}, domain.ReviewRunCompleted,
				domain.ReviewRunPatch{Verdict: domain.VerdictApproved, EndedAt: &ended})
			if err != nil || !moved {
				t.Fatalf("settle review run: moved=%t err=%v", moved, err)
			}
			if tc.turnEnded {
				chat.reviewer.writeUpdate(finishedCommand("review-call"))
				chat.reviewer.endTurn()
				chat.waitForReview("settle reviewer turn", domain.TurnStateCompleted, "The change", domain.ActivityStatusCompleted)
			}
			hostID := string(chat.reviewer.session)
			pid, ok := persistenthost.HostPID(chat.folder, hostID)
			if !ok {
				t.Fatal("reviewer has no host")
			}
			chat.stop()
			if tc.stopped {
				if err := persistenthost.Shutdown(ctx, chat.folder, hostID); err != nil {
					t.Fatal(err)
				}
				chat.reviewer.agent = t.TempDir()
			}
			if tc.inconclusive {
				if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGCONT) })
			}
			chat.start()
			engine := chat.engine()
			if err := engine.RecoverChatReviewers(ctx); (err != nil) != tc.inconclusive {
				t.Fatalf("recover reviewer: err=%v, want inconclusive=%t", err, tc.inconclusive)
			}
			chat.expectRun("after recovery", domain.ReviewRunCompleted)
			recoveredPID, recovered := persistenthost.HostPID(chat.folder, hostID)
			if tc.stopped && recovered {
				t.Fatal("boot launched a host for a stopped reviewer whose review had settled")
			}
			if !tc.stopped && (!recovered || recoveredPID != pid || chat.svc.HasLiveControllerForOwner(chat.owner()) == tc.inconclusive) {
				t.Fatal("unexpected recovery of the existing reviewer host")
			}
			switch {
			case tc.turnEnded:
				chat.expectReview("after recovery", domain.TurnStateCompleted, "The change", domain.ActivityStatusCompleted)
			case tc.stopped:
				chat.expectReview("after recovery", domain.TurnStateFailed, "The change", domain.ActivityStatusFailed)
			default:
				chat.expectReview("after recovery", domain.TurnStateRunning, "The change", domain.ActivityStatusRunning)
			}
			if tc.stopped {
				result, err := engine.TriggerWithOptions(ctx, chat.session, review.TriggerOptions{Harness: run.Harness, Rerun: true})
				if err != nil || !result.Created || !chat.svc.HasLiveControllerForOwner(chat.owner()) {
					t.Fatalf("explicit rerun did not restart the reviewer: created=%t err=%v", result.Created, err)
				}
			}
		})
	}
}

// Cancelling, reconfiguring, replacing and archiving a reviewer reach one that a
// restart could not reconnect, as they reach one the service is connected to. Until the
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
		"archive": {
			act: func(c *failedRestore) error { return c.engine.ArchiveReviewer(c.t.Context(), c.session) },
			run: domain.ReviewRunCancelled, asks: 1,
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

// An archived reviewer whose host did not answer keeps its turn through a service
// restart. The recovery leaves it alone; the look after it closes the turn.
func TestAServiceRestartFindsAnArchivedReviewer(t *testing.T) {
	chat := failRestore(newRequestedReview(t))
	if err := chat.engine.ArchiveReviewer(t.Context(), chat.session); err != nil {
		t.Fatal(err)
	}
	chat.stop()
	chat.signal(syscall.SIGCONT)
	eventually(t, "the host never acted on the stop", func() bool { return chat.hostGone(chat.reviewer.session) })
	chat.start()
	if err := chat.reviewedChat.engine().RecoverChatReviewers(t.Context()); err != nil {
		t.Fatal(err)
	}
	chat.expectReview("after the recovery", domain.TurnStateRunning, "The change", domain.ActivityStatusRunning)

	if err := chat.svc.LookForReleasedReviewers(t.Context()); err != nil {
		t.Fatal(err)
	}

	chat.expectReview("after the look", domain.TurnStateFailed, "The change", domain.ActivityStatusFailed)
	chat.expectAnswer("once its reviewer was found", domain.TurnStateRunning, "The build", true)
	if want := []domain.SessionID{"review-" + testReview}; !slices.Equal(*chat.stopped, want) {
		t.Fatalf("hosts told to stop = %q, want %q", *chat.stopped, want)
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

// startingService is a service that starts, with a startup check that a test
// lands at a chosen moment of a cancel.
type startingService struct {
	*sqlite.Store
	projectWorker
	engine *review.Engine
	// check is the moment the startup check runs, once.
	check string
	// waited is set once the cancel has waited for the recovery.
	waited bool
}

func (s *startingService) options(d *review.Deps) {
	s.Store = s.chat.st
	d.AwaitBootPass, d.Store, d.Sessions, d.Launcher = true, s, s, checkedLauncher{d.Launcher, s}
}

// checkedLauncher lets the startup check run while a reviewer is being stopped.
type checkedLauncher struct {
	review.Launcher
	start *startingService
}

func (l checkedLauncher) Destroy(ctx context.Context, handle string) error {
	l.start.at("during the stop")
	return l.Launcher.Destroy(ctx, handle)
}

func (s *startingService) at(moment string) {
	if s.check == moment {
		s.check = ""
		s.startupCheck()
	}
}

func (s *startingService) startupCheck() {
	s.chat.t.Helper()
	if err := s.engine.ApplyReviewerObservations(s.chat.t.Context(), ports.ReviewerObservationPass{ObservedAt: time.Now(), Boot: true}); err != nil {
		s.chat.t.Errorf("the startup check: %v", err)
	}
}

func (s *startingService) GetSession(ctx context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	s.at("before the cancel reads the pass")
	s.waited = true
	worker, found, err := s.projectWorker.GetSession(ctx, id)
	// Automatic review only looks at an idle worker.
	worker.Kind, worker.AutoReviewEnabled = domain.KindWorker, true
	worker.Activity = domain.Activity{State: domain.ActivityIdle, LastActivityAt: time.Now().Add(-time.Hour)}
	return worker, found, err
}

// reviewsAgain reports whether automatic review takes the commit again.
func (s *startingService) reviewsAgain() bool {
	s.chat.t.Helper()
	before := len(s.chat.runs())
	result, err := s.engine.TriggerWithOptions(s.chat.t.Context(), s.chat.session, review.TriggerOptions{Source: domain.ReviewTriggerAuto})
	if err != nil || result.SkipReason != "" {
		s.chat.t.Fatalf("automatic review skipped the worker: %q, %v", result.SkipReason, err)
	}
	return len(s.chat.runs()) > before
}

func (s *startingService) ListReviewsBySession(ctx context.Context, id domain.SessionID) ([]domain.Review, error) {
	reviews, err := s.Store.ListReviewsBySession(ctx, id)
	if s.waited {
		s.at("before the cancel has the lock")
	}
	return reviews, err
}

func (c *reviewedChat) runs() []domain.ReviewRun {
	c.t.Helper()
	runs, err := c.st.ListReviewRunsBySession(context.Background(), c.session)
	if err != nil {
		c.t.Fatal(err)
	}
	return runs
}

// A cancel that arrives while the service starts ends the pass as cancelled,
// wherever the startup check lands. Automatic review then leaves the commit alone.
func TestACancelWhileTheServiceStartsEndsThePassCancelled(t *testing.T) {
	for _, moment := range []string{"before the cancel reads the pass", "before the cancel has the lock", "during the stop", "after the cancel"} {
		for host, answers := range map[string]bool{"host answers again": true, "host does not answer": false} {
			t.Run(moment+", "+host, func(t *testing.T) {
				reviewed := newRequestedReview(t)
				start := &startingService{projectWorker: projectWorker{reviewed}}
				chat := failRestore(reviewed, start.options)
				start.engine, start.waited = chat.engine, false
				state, command := domain.TurnStateRunning, domain.ActivityStatusRunning
				if answers {
					chat.signal(syscall.SIGCONT)
					state, command = domain.TurnStateFailed, domain.ActivityStatusFailed
				}
				start.check = moment
				result, err := chat.engine.Cancel(t.Context(), chat.session)
				if err != nil {
					t.Fatal(err)
				}
				start.at("after the cancel")
				start.startupCheck()
				if len(result.CancelledRuns) != 1 {
					t.Fatalf("the cancel reports %+v, want the one pass", result.CancelledRuns)
				}
				chat.expectRun("after the cancel", domain.ReviewRunCancelled)
				if by := chat.runs()[0].CancelledBy; by != domain.ReviewCancelledByUser {
					t.Fatalf("cancelled by %q, want the user", by)
				}
				if want := []domain.SessionID{"review-" + testReview}; !slices.Equal(*chat.stopped, want) {
					t.Fatalf("hosts told to stop = %q, want %q", *chat.stopped, want)
				}
				chat.expectReview("after the cancel", state, "The change", command)
				if start.reviewsAgain() {
					t.Fatal("automatic review took the cancelled commit again")
				}
				chat.expectAnswer("once its review was cancelled", domain.TurnStateRunning, "The build", true)
			})
		}
	}
}

// Without a cancel the startup check still fails the pass, and automatic review
// takes the commit again.
func TestAPassLostInARestartIsReviewedAgain(t *testing.T) {
	reviewed := newRequestedReview(t)
	start := &startingService{projectWorker: projectWorker{reviewed}}
	chat := failRestore(reviewed, start.options)
	start.engine = chat.engine
	chat.signal(syscall.SIGCONT)
	start.startupCheck()
	chat.expectRun("after the startup check", domain.ReviewRunFailed)
	if reason := chat.runs()[0].FailureReason; reason != domain.ReviewFailureDaemonRestarted {
		t.Fatalf("the pass failed with %q", reason)
	}
	if !start.reviewsAgain() {
		t.Fatal("automatic review left the commit")
	}
}

// lostPass is a reviewer in the middle of its turn that was not restored, once
// the startup check has ended its pass.
func lostPass(t *testing.T) (*startingService, *failedRestore) {
	t.Helper()
	reviewed := newRequestedReview(t)
	start := &startingService{projectWorker: projectWorker{reviewed}}
	chat := failRestore(reviewed, start.options)
	start.engine = chat.engine
	start.startupCheck()
	chat.expectRun("after the startup check", domain.ReviewRunFailed)
	chat.expectReview("after the startup check", domain.TurnStateRunning, "The change", domain.ActivityStatusRunning)
	return start, chat
}

// Cancelling still stops such a reviewer, on its own host, and its turn ends once
// it is proven gone. The pass stays as the startup check left it.
func TestACancelAfterTheStartupCheckStopsTheReviewer(t *testing.T) {
	for host, tc := range map[string]struct {
		prepare func(*failedRestore)
		proven  bool
	}{
		"host answers again":   {prepare: func(c *failedRestore) { c.signal(syscall.SIGCONT) }, proven: true},
		"host does not answer": {prepare: func(*failedRestore) {}},
		"agent is already gone": {prepare: func(c *failedRestore) {
			host := c.hostRecord()
			agent := host.pid("providerPid")
			host.kill()
			_ = syscall.Kill(agent, syscall.SIGKILL)
			eventually(c.t, "the reviewer's agent still runs", func() bool { return processalive.Exited(agent) })
		}, proven: true},
	} {
		t.Run(host, func(t *testing.T) {
			_, chat := lostPass(t)
			state, command := domain.TurnStateRunning, domain.ActivityStatusRunning
			want := []domain.SessionID{"review-" + testReview}
			tc.prepare(chat)
			if tc.proven {
				state, command = domain.TurnStateFailed, domain.ActivityStatusFailed
			}
			result, err := chat.engine.Cancel(t.Context(), chat.session)
			if err != nil || len(result.CancelledRuns) != 0 {
				t.Fatalf("the cancel reports %+v, %v; want no pass", result.CancelledRuns, err)
			}
			if !slices.Equal(*chat.stopped, want) {
				t.Fatalf("hosts told to stop = %q, want %q", *chat.stopped, want)
			}
			chat.expectReview("after the cancel", state, "The change", command)
			chat.expectRun("after the cancel", domain.ReviewRunFailed)
			if reason := chat.runs()[0].FailureReason; reason != domain.ReviewFailureDaemonRestarted {
				t.Fatalf("the pass failed with %q", reason)
			}
			chat.expectAnswer("once its reviewer was stopped", domain.TurnStateRunning, "The build", true)

			if _, err := chat.engine.Cancel(t.Context(), chat.session); err != nil {
				t.Fatal(err)
			}
			if !tc.proven {
				// Its turn is still open, so the person can ask for the stop again.
				want = append(want, want[0])
			}
			if !slices.Equal(*chat.stopped, want) {
				t.Fatalf("hosts told to stop after another cancel = %q, want %q", *chat.stopped, want)
			}
			chat.expectReview("after another cancel", state, "The change", command)
			chat.expectRun("after another cancel", domain.ReviewRunFailed)
		})
	}
}

// Such a reviewer can also have been given up for one that then did not start. Its
// chat has no owner any more, and a cancel still stops it.
func TestACancelStopsAReplacedReviewerWhenTheNextDidNotStart(t *testing.T) {
	for host, answers := range map[string]bool{"host answers again": true, "host does not answer": false} {
		t.Run(host, func(t *testing.T) {
			_, chat := lostPass(t)
			_, err := chat.engine.TriggerWithOptions(t.Context(), chat.session, review.TriggerOptions{Config: domain.AgentConfig{Model: "another-model"}})
			if err == nil {
				t.Fatal("the next reviewer started beside the lost one")
			}
			chat.expectReview("after it was replaced", domain.TurnStateRunning, "The change", domain.ActivityStatusRunning)
			before := chat.runs()
			asked := len(*chat.stopped)
			state, command := domain.TurnStateRunning, domain.ActivityStatusRunning
			if answers {
				chat.signal(syscall.SIGCONT)
				state, command = domain.TurnStateFailed, domain.ActivityStatusFailed
			}

			result, err := chat.engine.Cancel(t.Context(), chat.session)

			if err != nil || len(result.CancelledRuns) != 0 {
				t.Fatalf("the cancel reports %+v, %v; want no pass", result.CancelledRuns, err)
			}
			if hosts := (*chat.stopped)[asked:]; !slices.Equal(hosts, []domain.SessionID{"review-" + testReview}) {
				t.Fatalf("hosts the cancel told to stop = %q, want the lost reviewer's own", hosts)
			}
			chat.expectReview("after the cancel", state, "The change", command)
			if runs := chat.runs(); !reflect.DeepEqual(runs, before) {
				t.Fatalf("the cancel changed the finished passes to %+v, want %+v", runs, before)
			}
			chat.expectAnswer("once its reviewer was stopped", domain.TurnStateRunning, "The build", true)
		})
	}
}

// Automatic review takes the commit of such a pass again. Cancelling that new
// pass ends it as cancelled, and the commit is then left alone.
func TestASecondCancelKeepsAutomaticReviewOffTheCommit(t *testing.T) {
	start, chat := lostPass(t)
	chat.signal(syscall.SIGCONT)
	if _, err := chat.engine.Cancel(t.Context(), chat.session); err != nil {
		t.Fatal(err)
	}
	chat.reviewer.agent = t.TempDir()
	if !start.reviewsAgain() {
		t.Fatal("automatic review left the commit after the first cancel")
	}
	result, err := chat.engine.Cancel(t.Context(), chat.session)
	if err != nil || len(result.CancelledRuns) != 1 {
		t.Fatalf("the second cancel reports %+v, %v; want the new pass", result.CancelledRuns, err)
	}
	if start.reviewsAgain() {
		t.Fatal("automatic review took the cancelled commit again")
	}
	states := map[domain.ReviewRunStatus]int{}
	for _, run := range chat.runs() {
		states[run.Status]++
	}
	if len(chat.runs()) != 2 || states[domain.ReviewRunFailed] != 1 || states[domain.ReviewRunCancelled] != 1 {
		t.Fatalf("the passes are %v, want one failed and one cancelled", states)
	}
}

// The recovery closes the turn of a reviewer whose agent is gone, and with it
// the pass. A cancel that arrived before is not lost, and only interrupts the
// agent that was started for it.
func TestACancelDuringTheRecoveryEndsThePassCancelled(t *testing.T) {
	chat := newRequestedReview(t)
	stopped := chat.detachReviewer()
	chat.stop()
	if err := persistenthost.Shutdown(t.Context(), chat.folder, string(chat.reviewer.session)); err != nil {
		t.Fatal(err)
	}
	chat.reviewer.agent = t.TempDir()
	chat.start()
	recovered := make(chan struct{})
	engine := chat.engine(func(d *review.Deps) { d.AwaitBootPass, d.ChatRecoveryDone = true, recovered })
	done := make(chan error, 1)
	go func() {
		_, err := engine.Cancel(t.Context(), chat.session)
		done <- err
	}()
	for deadline := time.Now().Add(2 * time.Second); chat.runs()[0].Status == domain.ReviewRunRunning && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if err := engine.RecoverChatReviewers(t.Context()); err != nil {
		t.Fatal(err)
	}
	close(recovered)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	chat.expectRun("after the cancel", domain.ReviewRunCancelled)
	if !chat.svc.HasLiveControllerForOwner(chat.owner()) || len(*stopped) != 0 {
		t.Fatalf("the cancel stopped a connected reviewer; hosts told to stop = %q", *stopped)
	}
}

func TestIdleReviewerStopsHostAndNextTriggerResumes(t *testing.T) {
	ctx := t.Context()
	chat := newRequestedReview(t)
	run := chat.runs()[0]
	hostID := string(chat.reviewer.session)
	oldPID, ok := persistenthost.HostPID(chat.folder, hostID)
	if !ok {
		t.Fatal("reviewer has no host")
	}
	ended := time.Now().UTC()
	if moved, err := chat.st.TransitionReviewRun(ctx, run.ID, []domain.ReviewRunStatus{domain.ReviewRunRunning},
		domain.ReviewRunCompleted, domain.ReviewRunPatch{Verdict: domain.VerdictApproved, EndedAt: &ended}); err != nil || !moved {
		t.Fatalf("submit review: moved=%t err=%v", moved, err)
	}

	now := ended.Add(31 * time.Minute)
	engine := chat.engine(func(d *review.Deps) { d.Clock = func() time.Time { return now } })
	reap := reaper.New(nil, chat.st, nil, reaper.Config{Clock: func() time.Time { return now }})
	reap.BindReviewers(engine)
	if err := reap.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	sweep := func() {
		t.Helper()
		if err := reap.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	sweep()
	if !processalive.Alive(oldPID) {
		t.Fatal("reviewer's still-running verdict turn lost its host")
	}
	chat.reviewer.writeUpdate(finishedCommand("review-call"))
	chat.reviewer.endTurn()
	chat.waitForReview("settle reviewer turn", domain.TurnStateCompleted, "The change", domain.ActivityStatusCompleted)

	owner := chat.owner()
	humanMessage := ports.ChatUserMessage{Text: "One more question", Origin: domain.MessageOriginHuman, ClientMessageID: "human-followup"}
	if _, err := chat.svc.SendForOwner(ctx, owner, humanMessage); err != nil {
		t.Fatal(err)
	}
	chat.reviewer.waitForPrompt(2)
	sweep()
	if !processalive.Alive(oldPID) {
		t.Fatal("accepted human turn lost its host")
	}
	chat.reviewer.write(map[string]any{"id": chat.reviewer.prompts()[1], "result": map[string]any{"stopReason": "end_turn"}})
	before, err := chat.st.ConversationForReview(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	var settledAt time.Time
	eventually(t, "reviewer chat did not settle", func() bool {
		var ready bool
		var err error
		settledAt, ready, err = chat.st.ReviewerTurnSettlement(ctx, owner.ID, before.ID)
		return err == nil && ready && !settledAt.IsZero()
	})
	now = settledAt.Add(30*time.Minute - time.Nanosecond)
	sweep()
	if !processalive.Alive(oldPID) {
		t.Fatal("reviewer stopped before the chat turn's full idle window")
	}
	now = now.Add(time.Nanosecond)
	sweep()
	if handle := chat.storedHandle(); handle != "" {
		t.Fatalf("first eligible sweep retained reviewer handle %q", handle)
	}
	eventually(t, "the original reviewer host did not exit after releasing ownership", func() bool {
		return chat.hostGone(chat.reviewer.session) && !processalive.Alive(oldPID)
	})
	chat.expectRun("after idle stop", domain.ReviewRunCompleted)

	chat.reviewer.agent = t.TempDir()
	result, err := engine.TriggerWithOptions(ctx, chat.session, review.TriggerOptions{Harness: run.Harness, Rerun: true})
	if err != nil || !result.Created {
		t.Fatalf("next trigger: created=%t err=%v", result.Created, err)
	}
	chat.reviewer.waitForPrompt(1)
	newPID, ok := persistenthost.HostPID(chat.folder, hostID)
	if !ok || newPID == oldPID {
		t.Fatal("next trigger did not start a replacement host")
	}
	inbox, err := os.ReadFile(filepath.Join(chat.reviewer.agent, "inbox"))
	if err != nil || bytes.Count(inbox, []byte(`"method":"session/resume"`)) != 1 {
		t.Fatalf("expected a single native history resume, err=%v", err)
	}
	row, err := chat.st.ConversationForReview(ctx, owner.ID)
	if err != nil || row.ID != before.ID {
		t.Fatalf("reviewer conversation identity changed, err=%v", err)
	}
	if moved, err := chat.st.TransitionReviewRun(ctx, result.Run.ID, []domain.ReviewRunStatus{domain.ReviewRunRunning},
		domain.ReviewRunCompleted, domain.ReviewRunPatch{Verdict: domain.VerdictApproved, EndedAt: &now}); err != nil || !moved {
		t.Fatalf("submit next verdict: moved=%t err=%v", moved, err)
	}
	chat.reviewer.endTurn()
	eventually(t, "reviewer history was lost or duplicated after resume", func() bool {
		history, err := chat.st.LoadConversationSnapshot(ctx, row.ID)
		return err == nil && len(history.Turns) == 3 && history.Turns[0].State == domain.TurnStateCompleted &&
			history.Turns[1].State == domain.TurnStateCompleted && history.Turns[2].State == domain.TurnStateCompleted
	})
}
