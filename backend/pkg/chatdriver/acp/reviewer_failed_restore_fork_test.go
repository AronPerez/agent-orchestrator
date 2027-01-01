//go:build !windows

package acp

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/review"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
)

// reviewerChats gives the review engine its reviewers' chats, as the daemon does.
type reviewerChats struct {
	review.ReviewerChatController
	chat *reviewedChat
}

func (r reviewerChats) SupportsReviewChat(domain.AgentHarness) bool { return true }

func (r reviewerChats) PreflightReviewChat(context.Context, domain.AgentHarness, string) error {
	return nil
}

func (r reviewerChats) SendReviewChat(ctx context.Context, id, message, batchID string) error {
	_, err := r.chat.svc.SendForOwner(ctx, domain.ReviewConversationOwner(id), ports.ChatUserMessage{
		Text: message, Origin: domain.MessageOriginDaemon, ClientMessageID: review.BatchMessageID(batchID),
	})
	return err
}

func (r reviewerChats) InterruptReviewChat(ctx context.Context, id string) error {
	err := r.chat.svc.InterruptForOwner(ctx, domain.ReviewConversationOwner(id))
	if errors.Is(err, chatsvc.ErrNoActiveTurn) || errors.Is(err, ports.ErrChatNoActiveTurn) {
		return nil
	}
	return err
}

func (r reviewerChats) RestoreReviewChat(ctx context.Context, start review.ReviewerChatStart) (string, error) {
	started, err := r.chat.svc.StartChat(ctx, chatsvc.StartConfig{
		Owner: domain.ReviewConversationOwner(start.ReviewID), SessionID: start.WorkerID, ProjectID: start.ProjectID,
		Kind: domain.KindWorker, Harness: start.Harness, DataDir: start.DataDir, WorkspacePath: start.WorkspacePath,
		Model: start.Model, Effort: start.Effort,
		SystemPrompt: start.SystemPrompt, ProviderConversationID: start.ProviderConversationID, ReconnectOnly: start.ReconnectOnly,
	})
	if err != nil {
		return "", persistenthost.LabelRestartRequired(err)
	}
	return started.ProviderConversationID, nil
}

func (r reviewerChats) ReviewChatAlive(id string) bool {
	return r.chat.svc.HasLiveControllerForOwner(domain.ReviewConversationOwner(id))
}

func (r reviewerChats) EndReviewChat(ctx context.Context, id string) error {
	return r.chat.svc.EndReviewChat(ctx, id)
}

func (r reviewerChats) StopReviewChat(ctx context.Context, id string) error {
	return r.chat.svc.StopForOwner(ctx, domain.ReviewConversationOwner(id))
}

func (r reviewerChats) SetReviewChatModel(ctx context.Context, id string, choice domain.AgentConfig) (domain.AgentConfig, error) {
	return r.chat.svc.SetReviewChatModel(ctx, id, choice)
}

func (r reviewerChats) StopIdleReviewChat(ctx context.Context, review domain.Review, cutoff, runSettledAt time.Time) error {
	return r.chat.svc.StopIdleReviewChat(ctx, review, cutoff, runSettledAt)
}

// chatReviewers resolves every reviewer to one that works in a chat.
type chatReviewers struct{ chatReviewer }

func (r chatReviewers) Reviewer(domain.ReviewerHarness) (ports.Reviewer, bool) {
	return r.chatReviewer, true
}

type chatReviewer struct {
	ports.Reviewer
	harness domain.AgentHarness
}

func (r chatReviewer) ReviewChatHarness() domain.AgentHarness { return r.harness }

func (r chatReviewer) ReviewMessage(_ context.Context, inv ports.ReviewInvocation) (string, error) {
	return inv.Prompt, nil
}

// projectWorker reads the worker with the project and folder a review needs; the
// harness starts it without them.
type projectWorker struct{ chat *reviewedChat }

func (w projectWorker) GetSession(ctx context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	worker, found, err := w.chat.st.GetSession(ctx, id)
	worker.ProjectID, worker.Metadata.WorkspacePath = testReviewProject, w.chat.folder
	return worker, found, err
}

// engine is the review engine over this chat. It has no terminals: a test that
// reaches for one fails.
func (c *reviewedChat) engine(options ...func(*review.Deps)) *review.Engine {
	deps := review.Deps{
		Store: c.st, Sessions: projectWorker{c}, PRs: c.st, Projects: c.st,
		Launcher: review.NewLauncher(chatReviewers{chatReviewer{harness: c.config.Harness}}, nil, c.folder, review.WithReviewerChat(reviewerChats{chat: c})),
	}
	for _, option := range options {
		option(&deps)
	}
	return review.New(deps)
}

func (c *reviewedChat) storedHandle() string {
	c.t.Helper()
	row, found, err := c.st.GetReviewByID(c.t.Context(), testReview)
	if err != nil || !found {
		c.t.Fatalf("read the review: found=%v err=%v", found, err)
	}
	return row.ReviewerHandleID
}

// syncBuffer is a log several goroutines write.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// failedRestore is a reviewer in the middle of its turn that a restarted
// service could not reconnect, because the reviewer's host did not answer.
type failedRestore struct {
	*reviewedChat
	engine  *review.Engine
	stopped *[]domain.SessionID
	log     *syncBuffer
	signal  func(syscall.Signal)
}

func newFailedRestore(t *testing.T) *failedRestore {
	t.Helper()
	return failRestore(newReviewedChat(t))
}

// failRestore restarts the service while chat's reviewer works, without getting
// the reviewer back. options are for the engine of the service that then runs.
func failRestore(chat *reviewedChat, options ...func(*review.Deps)) *failedRestore {
	t := chat.t
	t.Helper()
	c := &failedRestore{reviewedChat: chat, log: &syncBuffer{}}
	chat.log = c.log
	c.stopped = chat.detachReviewer()
	if err := chat.engine().RecoverChatReviewers(t.Context()); err != nil {
		t.Fatalf("reconnect the reviewer: %v", err)
	}
	if got := chat.storedHandle(); got != "review-chat:"+testReview {
		t.Fatalf("handle of the reconnected reviewer = %q", got)
	}
	pid, ok := persistenthost.HostPID(chat.folder, string(chat.reviewer.session))
	if !ok {
		t.Fatal("the reviewer has no host")
	}
	c.signal = func(sig syscall.Signal) {
		t.Helper()
		if err := syscall.Kill(pid, sig); err != nil {
			t.Fatal(err)
		}
	}
	chat.stop()
	c.signal(syscall.SIGSTOP)
	t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGCONT) })
	chat.start()
	c.engine = chat.engine(options...)
	if err := c.engine.RecoverChatReviewers(t.Context()); err == nil {
		t.Fatal("the service reconnected a reviewer whose host does not answer")
	}
	if got := chat.storedHandle(); got != "" {
		t.Fatalf("handle after the failed restore = %q, want none", got)
	}
	chat.expectReview("after the failed restore", domain.TurnStateRunning, "The change", domain.ActivityStatusRunning)
	return c
}

// A failed restore leaves no handle on the review. The worker's end still finds
// its reviewer, and closes its work only once the reviewer is proven gone.
func TestEndingAWorkerStopsAReviewerThatWasNotRestored(t *testing.T) {
	for end, stop := range map[string]func(*review.Engine, context.Context, domain.SessionID) error{
		"kill or archive": func(e *review.Engine, ctx context.Context, worker domain.SessionID) error {
			_, err := e.TerminateReviewer(ctx, worker, "")
			return err
		},
		"quit": (*review.Engine).TeardownReviewerTerminal,
	} {
		for host, answers := range map[string]bool{"host answers again": true, "host does not answer": false} {
			t.Run(end+", "+host, func(t *testing.T) {
				chat := newFailedRestore(t)
				state, command := domain.TurnStateRunning, domain.ActivityStatusRunning
				if answers {
					chat.signal(syscall.SIGCONT)
					state, command = domain.TurnStateFailed, domain.ActivityStatusFailed
				}
				if err := stop(chat.engine, t.Context(), chat.session); err != nil {
					t.Fatalf("the reviewer kept its worker from ending: %v", err)
				}
				if want := []domain.SessionID{"review-" + testReview}; !slices.Equal(*chat.stopped, want) {
					t.Fatalf("hosts told to stop = %q, want %q", *chat.stopped, want)
				}
				chat.expectReview("once its worker ended", state, "The change", command)
				if warned := strings.Contains(chat.log.String(), "level=WARN msg=\"reviewer not proven gone"); warned == answers {
					t.Fatalf("warned = %v, want %v; log:\n%s", warned, !answers, chat.log)
				}
				chat.expectAnswer("once its reviewer was stopped", domain.TurnStateRunning, "The build", true)
				if answers {
					return
				}
				// The host acts on the stop once it goes on. The reviewer's next
				// start closes what stayed open, when no later look has yet.
				chat.signal(syscall.SIGCONT)
				eventually(t, "the host never acted on the stop", func() bool { return chat.hostGone(chat.reviewer.session) })
				chat.expectReview("once its host was gone", state, "The change", command)
				// The scripted agent sends all of its folder's outbox when it starts. A
				// resumed agent does not send its earlier work again.
				chat.reviewer.agent = t.TempDir()
				chat.startReviewer()
				chat.expectReview("once the reviewer started again", domain.TurnStateFailed, "The change", domain.ActivityStatusFailed)
				// All the new agent writes up to here is stored once this message is.
				chat.reviewer.writeUpdate(namedText("next-message", " Reviewing again."))
				eventually(t, "the new agent's message was never stored", func() bool {
					_, text, _ := chat.review()
					return strings.HasSuffix(text, " Reviewing again.")
				})
				chat.expectReview("once the new agent wrote", domain.TurnStateFailed, "The change Reviewing again.", domain.ActivityStatusFailed)
			})
		}
	}
}

// A service that stops for a restart leaves such a reviewer running too, and the
// next start can reconnect it.
func TestAServiceRestartKeepsAReviewerThatWasNotRestored(t *testing.T) {
	chat := newFailedRestore(t)
	chat.stop()
	if len(*chat.stopped) != 0 {
		t.Fatalf("hosts told to stop = %q, want none", *chat.stopped)
	}
	chat.signal(syscall.SIGCONT)
	chat.start()
	if err := chat.reviewedChat.engine().RecoverChatReviewers(t.Context()); err != nil {
		t.Fatalf("reconnect the reviewer: %v", err)
	}
	chat.reviewer.writeUpdate(namedText("review-message", " is fine."))
	chat.waitForReview("the reviewer's work was lost", domain.TurnStateRunning, "The change is fine.", domain.ActivityStatusRunning)
}

// A reviewer that never worked keeps neither its worker from ending nor another
// reviewer from taking over.
func TestEndingAWorkerWhoseReviewerNeverWorked(t *testing.T) {
	for _, mode := range []domain.ReviewerInterfaceMode{domain.ReviewerInterfaceChat, domain.ReviewerInterfaceTUI} {
		t.Run(string(mode), func(t *testing.T) {
			log := &syncBuffer{}
			chat := &reviewedChat{hostedChat: newHostedTurn(t)}
			chat.log = log
			stopped := chat.detachReviewer()
			now := time.Now().UTC()
			if err := chat.st.UpsertProject(t.Context(), domain.ProjectRecord{ID: testReviewProject, Path: chat.folder, RegisteredAt: now}); err != nil {
				t.Fatal(err)
			}
			if err := chat.st.UpsertReview(t.Context(), domain.Review{
				ID: testReview, SessionID: chat.session, ProjectID: testReviewProject, Harness: domain.ReviewerHarness(chat.config.Harness),
				InterfaceMode: mode, CreatedAt: now, UpdatedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := chat.engine().SwitchReviewer(t.Context(), chat.session, domain.ReviewerCodex, domain.AgentConfig{}); err != nil {
				t.Fatal(err)
			}
			asks := len(*stopped)
			if _, err := chat.engine().SwitchReviewer(t.Context(), chat.session, domain.ReviewerCopilot, domain.AgentConfig{}); err != nil {
				t.Fatal(err)
			}
			if len(*stopped) != asks {
				t.Fatalf("hosts told to stop = %q, want none for a retired reviewer", (*stopped)[asks:])
			}
			if _, err := chat.engine().TerminateReviewer(t.Context(), chat.session, ""); err != nil {
				t.Fatal(err)
			}
			if err := chat.engine().TeardownReviewerTerminal(t.Context(), chat.session); err != nil {
				t.Fatal(err)
			}
			if mode == domain.ReviewerInterfaceTUI && len(*stopped) != 0 {
				t.Fatalf("hosts told to stop for a reviewer in a terminal = %q, want none", *stopped)
			}
			if got := log.String(); strings.Contains(got, "reviewer") {
				t.Fatalf("log = %s, want nothing about the reviewer", got)
			}
		})
	}
}
