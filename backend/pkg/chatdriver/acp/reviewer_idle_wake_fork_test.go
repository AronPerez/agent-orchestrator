//go:build !windows

package acp

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/review"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	reviewsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/review"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

// connect gives the running service the review engine, as the daemon does.
func (r *idleReviewer) connect() {
	r.svc.SetReviewerWakeCallback(r.eng.WakeReviewer)
}

func newStoppedReviewer(t *testing.T) *idleReviewer {
	t.Helper()
	r := newIdleReviewer(t)
	r.connect()
	r.stopIdle()
	return r
}

func (r *idleReviewer) stopIdle() {
	r.t.Helper()
	if err := r.reap.Tick(r.t.Context()); err != nil {
		r.t.Fatal(err)
	}
	r.expectPage("after the idle stop", ports.ChatControllerHibernated)
	r.reviewer.agent = r.t.TempDir()
}

func (r *idleReviewer) restartService() {
	r.t.Helper()
	r.stop()
	r.start()
	r.connect()
	if err := r.eng.RecoverChatReviewers(r.t.Context()); err != nil {
		r.t.Fatal(err)
	}
}

func (r *idleReviewer) expectPage(when string, want ports.ChatControllerState) {
	r.t.Helper()
	page, err := r.svc.SnapshotForReview(r.t.Context(), testReview)
	if err != nil || page.Controller != want {
		r.t.Fatalf("%s the reviewer's page reads %q, err=%v; want %q", when, page.Controller, err, want)
	}
}

func (r *idleReviewer) write(id string) error {
	_, err := r.svc.SendForOwner(r.t.Context(), r.owner(), ports.ChatUserMessage{
		Text: "question " + id, ClientMessageID: id, Origin: domain.MessageOriginHuman,
	})
	return err
}

func (r *idleReviewer) written() (ids []string) {
	r.t.Helper()
	conversation, err := r.st.ConversationForReview(r.t.Context(), testReview)
	if err != nil {
		r.t.Fatal(err)
	}
	chat, err := r.st.LoadConversationSnapshot(r.t.Context(), conversation.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, message := range chat.Messages {
		if message.Origin == domain.MessageOriginHuman {
			ids = append(ids, message.ClientMessageID)
		}
	}
	return ids
}

// asked counts how often the reviewer's present agent was given a request.
func (r *idleReviewer) asked(method string) int {
	r.t.Helper()
	inbox, err := os.ReadFile(filepath.Join(r.reviewer.agent, "inbox"))
	if err != nil && !os.IsNotExist(err) {
		r.t.Fatal(err)
	}
	return bytes.Count(inbox, []byte(`"method":"`+method+`"`))
}

func (r *idleReviewer) expectResumedOnce() {
	r.t.Helper()
	if resumed, created := r.asked("session/resume"), r.asked("session/new"); resumed != 1 || created != 0 {
		r.t.Fatalf("the reviewer's conversation was resumed %d times and begun %d times, want resumed once", resumed, created)
	}
}

// A person's message starts a reviewer that was stopped for being idle, and is
// answered from the reviewer's earlier conversation.
func TestAMessageWakesAnIdleStoppedReviewer(t *testing.T) {
	for name, before := range map[string]func(*idleReviewer){
		"while the service runs":        func(*idleReviewer) {},
		"after the service restarted":   (*idleReviewer).restartService,
		"after it restarted repeatedly": func(r *idleReviewer) { r.restartService(); r.restartService() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStoppedReviewer(t)
			earlier, err := r.st.ConversationForReview(t.Context(), testReview)
			if err != nil {
				t.Fatal(err)
			}
			before(r)
			r.expectPage("before the message", ports.ChatControllerHibernated)

			if err := r.write("one"); err != nil {
				t.Fatalf("send the message: %v", err)
			}
			r.reviewer.waitForPrompt(1)
			r.reviewer.writeUpdate(namedText("answer", "Because of the lock."))
			r.reviewer.endTurn()
			r.expectResumedOnce()
			eventually(t, "the message was never answered in the earlier conversation", func() bool {
				chat, err := r.st.LoadConversationSnapshot(t.Context(), earlier.ID)
				return err == nil && len(chat.Turns) == 2 && chat.Turns[1].State == domain.TurnStateCompleted &&
					slices.ContainsFunc(chat.Messages, func(m domain.ConversationMessage) bool { return m.Text == "Because of the lock." })
			})
			r.expectPage("once it has answered", ports.ChatControllerReady)

			if err := r.write("two"); err != nil {
				t.Fatalf("send another message: %v", err)
			}
			r.reviewer.waitForPrompt(2)
			r.expectResumedOnce()
			if pid, ok := persistenthost.HostPID(r.folder, string(r.reviewer.session)); !ok || pid == r.pid {
				t.Fatalf("the reviewer's host is %d, running=%v; want a new one", pid, ok)
			}
		})
	}
}

func TestCancelDuringReviewWake(t *testing.T) {
	r := newStoppedReviewer(t)
	r.cancelDuringStart(r.eng, true)
}

type cancelQueuedPass struct {
	review.Store
	cancel func()
}

func (s cancelQueuedPass) InsertReviewRun(ctx context.Context, run domain.ReviewRun) error {
	if err := s.Store.InsertReviewRun(ctx, run); err != nil {
		return err
	}
	s.cancel()
	return nil
}

func TestCancelQueuedReviewDoesNotWakeReviewer(t *testing.T) {
	r := newStoppedReviewer(t)
	engine := r.engine(func(d *review.Deps) {
		d.Store = cancelQueuedPass{d.Store, func() { r.cancelPass(r.eng, domain.ReviewRunQueued) }}
	})
	starts := len(r.reviewerStarts)
	if _, err := engine.TriggerWithOptions(t.Context(), r.session, review.TriggerOptions{Rerun: true}); err != nil {
		t.Fatal(err)
	}
	if got := len(r.reviewerStarts) - starts; got != 0 {
		t.Errorf("cancelled queued review started %d agents", got)
	}
	r.expectPage("after cancelling the queued review", ports.ChatControllerHibernated)
	r.expectReview("after cancelling the queued review", domain.TurnStateCompleted, "The change", domain.ActivityStatusCompleted)
}

func (r *idleReviewer) holdResume() {
	t := r.t
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.reviewer.agent, "hold-resume"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r.svc.SetReviewerWakeCallback(func(ctx context.Context, row domain.Review) error {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return r.eng.WakeReviewer(ctx, row)
	})
}

func (r *idleReviewer) holdWake(msg ports.ChatUserMessage) <-chan error {
	t := r.t
	t.Helper()
	r.holdResume()
	request, disconnect := context.WithCancel(t.Context())
	t.Cleanup(disconnect)
	sent := make(chan error, 1)
	go func() {
		_, err := r.svc.SendForOwner(request, r.owner(), msg)
		sent <- err
	}()
	eventually(t, "reviewer never began resuming", func() bool { return r.asked("session/resume") == 1 })
	disconnect()
	return sent
}

func TestHTTPShutdownCancelsReviewerWake(t *testing.T) {
	r := newStoppedReviewer(t)
	r.holdResume()
	srv, err := httpd.NewWithDeps(config.Config{
		Host: config.LoopbackHost, RunFilePath: filepath.Join(r.folder, "running.json"), ShutdownTimeout: 3 * time.Second,
	}, nil, nil, httpd.APIDeps{Conversations: r.svc})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- srv.Run(t.Context()) }()
	defer srv.RequestShutdown()
	ctx, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	url := "http://" + srv.Addr().String() + "/api/v1/reviews/" + testReview + "/conversation/messages"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(`{"text":"question","clientMessageId":"one"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	sent := make(chan error, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			err = errors.New(resp.Status)
		}
		sent <- err
	}()
	eventually(t, "HTTP send did not start a resume", func() bool { return r.asked("session/resume") == 1 })
	disconnect()
	if err := <-sent; !errors.Is(err, context.Canceled) {
		t.Fatalf("disconnect returned %v", err)
	}
	srv.RequestShutdown()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := r.written(); len(got) != 0 {
		t.Fatalf("cancelled question stored: %v", got)
	}
	r.restartService()
	r.reviewer.agent = t.TempDir()
	if err := r.write("one"); err != nil {
		t.Fatal(err)
	}
	r.reviewer.waitForPrompt(1)
	r.expectResumedOnce()
}

type shutdownChat struct {
	sessionmanager.ChatLauncher
	svc *chatsvc.Service
}

func (c shutdownChat) ExitChat(ctx context.Context, id domain.SessionID) error {
	return c.svc.ExitChat(ctx, id)
}

func TestShutdownCancelsReviewerWake(t *testing.T) {
	for _, action := range []string{"quit", "force stop"} {
		t.Run(action, func(t *testing.T) {
			r := newStoppedReviewer(t)
			r.setState(domain.ActivityActive)
			manager := sessionmanager.New(sessionmanager.Deps{
				Store: r.st, Chat: shutdownChat{svc: r.svc}, Lifecycle: lifecycle.New(r.st, nil), DataDir: r.folder,
			})
			manager.SetReviewerTerminator(reviewsvc.New(r.eng, r.st))
			sent := r.holdWake(ports.ChatUserMessage{Text: "question", ClientMessageID: "one", Origin: domain.MessageOriginHuman})
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			var err error
			if action == "quit" {
				err = manager.StopAgentsForQuit(ctx)
			} else {
				_, err = manager.ForceStopWorkersForShutdown(ctx, r.folder, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := <-sent; !errors.Is(err, context.Canceled) {
				t.Fatalf("shutdown should cancel the wake, got %v", err)
			}
			if state := r.record().Activity.State; state != domain.ActivityExited {
				t.Fatalf("worker state = %v, want exited", state)
			}
			if action == "quit" {
				if _, err := os.Stat(filepath.Join(r.folder, "resume-after-quit", string(r.session))); err != nil {
					t.Fatal(err)
				}
			}
			if got := r.written(); len(got) != 0 {
				t.Fatalf("cancelled question stored: %v", got)
			}
		})
	}
}

func TestEndingWorkerCancelsReviewerWake(t *testing.T) {
	r := newStoppedReviewer(t)
	msg := ports.ChatUserMessage{Text: "question", ClientMessageID: "one", Origin: domain.MessageOriginHuman}
	sent := r.holdWake(msg)
	if _, err := r.eng.TerminateReviewer(t.Context(), r.session, "worker ended"); err != nil {
		t.Fatal(err)
	}
	if err := <-sent; !errors.Is(err, context.Canceled) {
		t.Fatalf("worker end should cancel the wake before its deadline, got %v", err)
	}
	r.expectPage("after worker end", ports.ChatControllerStopped)
	if got := r.written(); len(got) != 0 {
		t.Fatalf("cancelled question stored: %v", got)
	}
	r.reviewer.agent = t.TempDir()
	if _, err := r.eng.RestoreReviewer(t.Context(), r.session); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.SendForOwner(t.Context(), r.owner(), msg); err != nil {
		t.Fatal(err)
	}
	r.reviewer.waitForPrompt(1)
	if got := r.written(); !slices.Equal(got, []string{"one"}) {
		t.Fatalf("retried question stored: %v", got)
	}
}

func TestArchivingReviewerCancelsItsWake(t *testing.T) {
	for name, fails := range map[string]bool{"archived": false, "the archive fails": true} {
		t.Run(name, func(t *testing.T) {
			r := newStoppedReviewer(t)
			msg := ports.ChatUserMessage{Text: "question", ClientMessageID: "one", Origin: domain.MessageOriginHuman}
			sent := r.holdWake(msg)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want := ports.ChatControllerStopped
			if fails {
				cancel()
				want = ports.ChatControllerHibernated
			}
			if err := r.eng.ArchiveReviewer(ctx, r.session); (err != nil) != fails {
				t.Fatalf("archive the reviewer: %v", err)
			}
			if err := <-sent; !errors.Is(err, context.Canceled) {
				t.Fatalf("archiving should cancel the wake before its deadline, got %v", err)
			}
			r.expectPage("after the archive", want)
			if got := r.written(); len(got) != 0 {
				t.Fatalf("cancelled question stored: %v", got)
			}
			if !r.hostGone(r.reviewer.session) {
				t.Fatal("the cancelled wake left an agent running")
			}
			r.reviewer.agent = t.TempDir()
			if _, err := r.svc.SendForOwner(t.Context(), r.owner(), msg); (err == nil) != fails {
				t.Fatalf("retry the question: %v", err)
			}
			if !fails {
				r.expectPage("after the retry", ports.ChatControllerStopped)
				return
			}
			r.reviewer.waitForPrompt(1)
			r.expectResumedOnce()
			if got := r.written(); !slices.Equal(got, []string{"one"}) {
				t.Fatalf("retried question stored: %v", got)
			}
		})
	}
}

func TestReviewerWakeSurvivesCancelledSend(t *testing.T) {
	r := newStoppedReviewer(t)
	request, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.svc.SetReviewerWakeCallback(func(ctx context.Context, row domain.Review) error {
		cancel()
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > ports.ChatStartLimit {
			t.Errorf("reviewer wake deadline %v exceeds the chat start limit or is missing", deadline)
		}
		return r.eng.WakeReviewer(ctx, row)
	})
	msg := ports.ChatUserMessage{Text: "question one", ClientMessageID: "one", Origin: domain.MessageOriginHuman}
	if _, err := r.svc.SendForOwner(request, r.owner(), msg); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled send returned %v", err)
	}
	r.expectPage("after the sender disconnected", ports.ChatControllerReady)
	if got := r.written(); len(got) != 0 {
		t.Fatalf("cancelled send stored %v", got)
	}
	if _, err := r.svc.SendForOwner(t.Context(), r.owner(), msg); err != nil {
		t.Fatal(err)
	}
	r.reviewer.waitForPrompt(1)
	r.expectResumedOnce()
}

// However much arrives at once, one reviewer starts and every message reaches it.
func TestMessagesAndAReviewWakeOneReviewer(t *testing.T) {
	for name, tc := range map[string]struct{ reviewed, messageFirst bool }{
		"two messages":              {},
		"two messages and a review": {reviewed: true},
		"a review after a message":  {reviewed: true, messageFirst: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newStoppedReviewer(t)
			harness := r.runs()[0].Harness
			ready := make(chan struct{})
			var all sync.WaitGroup
			start := func(act func() error) {
				all.Go(func() {
					<-ready
					if err := act(); err != nil {
						t.Error(err)
					}
				})
			}
			if tc.messageFirst {
				if err := r.write("one"); err != nil {
					t.Fatal(err)
				}
			} else {
				start(func() error { return r.write("one") })
			}
			start(func() error { return r.write("two") })
			if tc.reviewed {
				start(func() error {
					_, err := r.eng.TriggerWithOptions(t.Context(), r.session, review.TriggerOptions{Harness: harness, Rerun: true})
					return err
				})
			}
			close(ready)
			all.Wait()
			r.expectResumedOnce()
			got := r.written()
			slices.Sort(got)
			if !slices.Equal(got, []string{"one", "two"}) {
				t.Fatalf("the reviewer's chat holds the messages %v", got)
			}
			if active := slices.ContainsFunc(r.runs(), func(run domain.ReviewRun) bool { return run.Status.IsActive() }); active != tc.reviewed {
				t.Fatalf("a review is under way: %v, want %v", active, tc.reviewed)
			}
		})
	}
}

// The reviewer's last work is still long ago when it wakes, so the idle stop can come
// before the message does.
func TestAWokenReviewerIsStoppedBeforeItsMessage(t *testing.T) {
	r := newStoppedReviewer(t)
	wakes := 0
	r.svc.SetReviewerWakeCallback(func(ctx context.Context, row domain.Review) error {
		if err := r.eng.WakeReviewer(ctx, row); err != nil {
			return err
		}
		if wakes++; wakes == 1 {
			r.stopIdle()
		}
		return nil
	})
	if err := r.write("one"); err != nil || wakes != 2 {
		t.Fatalf("send the message: %d wakes, err=%v", wakes, err)
	}
	r.reviewer.waitForPrompt(1)
	r.expectResumedOnce()
}

// A message starts the reviewer as the Resume button does, and as a review does but
// for the task it is told to expect.
func TestAWokenReviewerStartsAsItsOtherResumesDo(t *testing.T) {
	launch := func(resume func(*idleReviewer) error) LaunchConfig {
		r := newStoppedReviewer(t)
		conversation, err := r.st.ConversationForReview(t.Context(), testReview)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.st.SetConversationSettings(t.Context(), conversation.ID, domain.ConversationSettings{Model: "chosen-model"}, r.now); err != nil {
			t.Fatal(err)
		}
		r.reviewerStarts = nil
		if err := resume(r); err != nil {
			t.Fatal(err)
		}
		if len(r.reviewerStarts) != 1 {
			t.Fatalf("the reviewer started %d times, want once", len(r.reviewerStarts))
		}
		cfg := r.reviewerStarts[0]
		if cfg.DataDir != r.folder || cfg.WorkspacePath != r.folder {
			t.Fatalf("the reviewer works in %q with data in %q, want %q", cfg.WorkspacePath, cfg.DataDir, r.folder)
		}
		cfg.DataDir, cfg.WorkspacePath, cfg.Env = "", "", nil
		return cfg
	}
	woken := launch(func(r *idleReviewer) error { return r.write("one") })
	if !woken.ReadOnly || woken.Model != "chosen-model" || woken.ProviderConversationID != "provider-session" {
		t.Fatalf("the woken reviewer is read-only %v, on %q, with the conversation %q", woken.ReadOnly, woken.Model, woken.ProviderConversationID)
	}
	resumed := launch(func(r *idleReviewer) error { _, err := r.eng.RestoreReviewer(t.Context(), r.session); return err })
	if !reflect.DeepEqual(woken, resumed) {
		t.Fatalf("a message starts the reviewer with\n%+v\nand Resume with\n%+v", woken, resumed)
	}
	reviewed := launch(func(r *idleReviewer) error {
		_, err := r.eng.TriggerWithOptions(t.Context(), r.session, review.TriggerOptions{Harness: r.runs()[0].Harness, Rerun: true})
		return err
	})
	reviewed.SystemPrompt = woken.SystemPrompt
	if !reflect.DeepEqual(woken, reviewed) {
		t.Fatalf("a message starts the reviewer with\n%+v\nand a review with\n%+v", woken, reviewed)
	}
}

// Only an idle stop leaves a reviewer that a message starts again.
func TestAMessageWakesNoOtherReviewer(t *testing.T) {
	endWorker := func(r *idleReviewer) error {
		_, err := r.eng.TerminateReviewer(r.t.Context(), r.session, "the worker ends")
		return err
	}
	for name, tc := range map[string]struct {
		running bool
		stop    func(*idleReviewer) error
	}{
		"ended with its worker":                    {running: true, stop: endWorker},
		"idle-stopped, then ended with its worker": {stop: endWorker},
		"idle-stopped, then its worker was put away": {stop: func(r *idleReviewer) error {
			return r.eng.TeardownReviewerTerminal(r.t.Context(), r.session)
		}},
		"archived": {stop: func(r *idleReviewer) error { return r.eng.ArchiveReviewer(r.t.Context(), r.session) }},
		"woken, then force-stopped": {stop: func(r *idleReviewer) error {
			if err := r.write("woke it"); err != nil {
				return err
			}
			return errors.Join(r.svc.StopForOwner(r.t.Context(), r.owner()),
				r.st.ClearReviewerHandleByHarness(r.t.Context(), r.session, r.runs()[0].Harness))
		}},
		"replaced by another agent": {stop: func(r *idleReviewer) error {
			_, err := r.eng.SwitchReviewer(r.t.Context(), r.session, domain.ReviewerCodex, domain.AgentConfig{})
			return err
		}},
		"another agent was asked for a review": {stop: func(r *idleReviewer) error {
			_, err := r.eng.TriggerWithOptions(r.t.Context(), r.session, review.TriggerOptions{Harness: domain.ReviewerCodex})
			return err
		}},
		"lost": {running: true, stop: func(r *idleReviewer) error {
			r.signal(syscall.SIGKILL)
			eventually(r.t, "the service never noticed the lost reviewer", func() bool { return !r.svc.HasLiveControllerForOwner(r.owner()) })
			return nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newIdleReviewer(t)
			r.connect()
			if !tc.running {
				r.stopIdle()
			}
			asleep, _, err := r.st.GetReviewByID(t.Context(), testReview)
			if err != nil {
				t.Fatal(err)
			}
			if err := tc.stop(r); err != nil {
				t.Fatal(err)
			}
			r.expectPage("after that stop", ports.ChatControllerStopped)
			before := r.written()
			if err := r.eng.WakeReviewer(t.Context(), asleep); err != nil || r.svc.HasLiveControllerForOwner(r.owner()) {
				t.Fatalf("a wake that was already under way: reviewer runs %v, err=%v", r.svc.HasLiveControllerForOwner(r.owner()), err)
			}
			for _, restarted := range []bool{false, true} {
				if restarted {
					r.stop()
					r.start()
					r.connect()
				}
				if err := r.write("one"); err == nil || errors.Is(err, ports.ErrChatResumeFailed) {
					t.Fatalf("service restarted %v: the message returned %v, want it refused", restarted, err)
				}
				if got := r.written(); !slices.Equal(got, before) || r.svc.HasLiveControllerForOwner(r.owner()) {
					t.Fatalf("service restarted %v: stored %v, reviewer runs %v", restarted, got, r.svc.HasLiveControllerForOwner(r.owner()))
				}
			}
		})
	}
}

// A message cannot start a reviewer whose idle stop its host never confirmed. It is
// refused with the reason, and wakes the reviewer once the host has answered.
func TestAMessageAfterAnUnconfirmedIdleStop(t *testing.T) {
	for name, killed := range map[string]bool{"its host hangs": false, "its host was killed": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newIdleReviewer(t)
			r.connect()
			r.signal(syscall.SIGSTOP)
			if err := r.reap.Tick(t.Context()); err == nil {
				t.Fatal("the idle stop of a hung host did not fail")
			}
			if killed {
				r.signal(syscall.SIGKILL)
			}
			r.reviewer.agent = t.TempDir()
			if err := r.write("one"); !errors.Is(err, ports.ErrChatResumeFailed) || errors.Is(err, chatsvc.ErrControllerHandoff) {
				t.Fatalf("the message returned %v, want that the reviewer could not start", err)
			}
			if got := r.written(); len(got) != 0 {
				t.Fatalf("the refused message was stored: %v", got)
			}
			if killed {
				return
			}
			r.signal(syscall.SIGCONT)
			eventually(t, "the message never woke the reviewer", func() bool { return r.write("one") == nil })
			r.reviewer.waitForPrompt(1)
			r.expectResumedOnce()
		})
	}
}

// A page that is open learns of a reviewer that sleeps, wakes or no longer can.
func TestAnOpenPageLearnsThatAReviewerSleeps(t *testing.T) {
	r := newIdleReviewer(t)
	r.connect()
	told := func(when string, act func() error) {
		t.Helper()
		seq, err := r.st.LatestSeq(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if err := act(); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		events, err := r.st.EventsAfter(t.Context(), seq, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range events {
			if event.Type == "session_updated" && bytes.Contains([]byte(event.Payload), []byte(`"reviewId":"`+testReview+`"`)) {
				return
			}
		}
		t.Fatalf("%s: the page was not told", when)
	}
	told("the idle stop", func() error { return r.reap.Tick(t.Context()) })
	told("its worker's end", func() error {
		_, err := r.eng.TerminateReviewer(t.Context(), r.session, "the worker ends")
		return err
	})
}
