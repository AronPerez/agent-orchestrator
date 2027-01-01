package acp

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
)

const (
	testReview        = "review-1"
	testReviewProject = "reviewed"
)

// reviewedChat is a worker and its reviewer, each an agent on a host process of
// its own, in the middle of a turn. The reviewer is also running a command.
type reviewedChat struct {
	*hostedChat
	// reviewerStarts are the starts of the reviewer's agent.
	reviewerStarts []LaunchConfig
	reviewer       *hostedChat
}

func newReviewedChat(t *testing.T, options ...func(*hostedChat)) *reviewedChat {
	t.Helper()
	c := newWorkerToReview(t, options...)
	now := time.Now().UTC()
	if err := c.st.UpsertReview(t.Context(), domain.Review{
		ID: testReview, SessionID: c.session, ProjectID: testReviewProject, Harness: domain.ReviewerHarness(c.config.Harness),
		InterfaceMode: domain.ReviewerInterfaceChat, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	c.startReviewer()
	if _, err := c.svc.SendForOwner(t.Context(), c.owner(), ports.ChatUserMessage{
		Text: "Review the change.", ClientMessageID: "review-asked", Origin: domain.MessageOriginDaemon,
	}); err != nil {
		t.Fatal(err)
	}
	c.reviewerWorks()
	return c
}

// newWorkerToReview is the worker alone; its reviewer has an agent but no review yet.
func newWorkerToReview(t *testing.T, options ...func(*hostedChat)) *reviewedChat {
	t.Helper()
	worker := newHostedTurn(t, options...)
	hostID := domain.SessionID("review-" + testReview)
	c := &reviewedChat{hostedChat: worker, reviewer: &hostedChat{
		turnlessChat: &turnlessChat{t: t, st: worker.st, session: hostID, folder: worker.folder, hostGone: worker.hostGone},
		agent:        t.TempDir(),
	}}
	c.config.ReadOnly = func(LaunchConfig) ReadOnlySession { return ReadOnlySession{} }
	c.config.Probe = func(context.Context) error { return nil }
	launchWorker := c.config.Launch
	c.config.Launch = func(ctx context.Context, cfg LaunchConfig) (Launch, error) {
		if !cfg.ReadOnly {
			return launchWorker(ctx, cfg)
		}
		c.reviewerStarts = append(c.reviewerStarts, cfg)
		return Launch{
			Command: os.Args[0], Args: []string{"-test.run=^TestScriptedAgent$"},
			Env: map[string]string{"AO_TEST_SCRIPTED_AGENT": c.reviewer.agent},
		}, nil
	}
	t.Cleanup(func() { _ = persistenthost.Shutdown(context.Background(), c.folder, string(hostID)) })
	if err := c.st.UpsertProject(t.Context(), domain.ProjectRecord{ID: testReviewProject, Path: c.folder, RegisteredAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	c.stop()
	c.start()
	return c
}

// reviewerWorks brings the asked reviewer to the middle of a message and a command.
func (c *reviewedChat) reviewerWorks() {
	c.t.Helper()
	c.reviewer.waitForPrompt(1)
	c.reviewer.writeUpdate(runningCommand("review-call"))
	c.reviewer.writeUpdate(namedText("review-message", "The change"))
	c.waitForReview("the review never began", domain.TurnStateRunning, "The change", domain.ActivityStatusRunning)
}

func (c *reviewedChat) owner() domain.ConversationOwner {
	return domain.ReviewConversationOwner(testReview)
}

func (c *reviewedChat) startReviewer() {
	c.t.Helper()
	if _, err := c.svc.Start(c.t.Context(), chatsvc.StartConfig{
		Owner: c.owner(), SessionID: c.session, ProjectID: testReviewProject, Harness: c.config.Harness, WorkspacePath: c.folder, DataDir: c.folder,
		ProviderConversationID: "provider-session",
	}); err != nil {
		c.t.Fatalf("start the reviewer: %v", err)
	}
}

// review reads the reviewer's one turn, its text and the state of its command.
func (c *reviewedChat) review() (state domain.TurnState, text string, command domain.ActivityStatus) {
	c.t.Helper()
	conversation, err := c.st.ConversationForReview(context.Background(), testReview)
	if err != nil {
		c.t.Fatal(err)
	}
	snapshot, err := c.st.LoadConversationSnapshot(context.Background(), conversation.ID)
	if err != nil {
		c.t.Fatal(err)
	}
	if len(snapshot.Turns) != 1 {
		c.t.Fatalf("turns of the reviewer = %+v, want one", snapshot.Turns)
	}
	for _, message := range snapshot.Messages {
		if message.Role == domain.MessageRoleAssistant {
			text += message.Text
		}
	}
	for _, item := range snapshot.Activities {
		if strings.HasSuffix(item.ProviderItemID, "review-call") {
			command = item.Status
		}
	}
	return snapshot.Turns[0].State, text, command
}

func (c *reviewedChat) expectReview(when string, state domain.TurnState, text string, command domain.ActivityStatus) {
	c.t.Helper()
	if gotState, gotText, gotCommand := c.review(); gotState != state || gotText != text || gotCommand != command {
		c.t.Fatalf("%s the reviewer's turn is %s with %q and its command %s; want %s with %q and %s",
			when, gotState, gotText, gotCommand, state, text, command)
	}
}

func (c *reviewedChat) waitForReview(failure string, state domain.TurnState, text string, command domain.ActivityStatus) {
	c.t.Helper()
	eventually(c.t, failure, func() bool {
		gotState, gotText, gotCommand := c.review()
		return gotState == state && gotText == text && gotCommand == command
	})
}

// A reviewer is an agent of its own: it goes on when its worker's agent is gone.
func TestReviewGoesOnWhenItsWorkersAgentIsGone(t *testing.T) {
	for name, lose := range map[string]func(c *reviewedChat){
		"while the service runs": func(c *reviewedChat) {
			c.killAgent()
			c.waitForAnswer("The build", false)
		},
		"while the service is stopped": func(c *reviewedChat) {
			c.stop()
			c.killAgent()
			c.start()
		},
	} {
		t.Run(name, func(t *testing.T) {
			chat := newReviewedChat(t)
			lose(chat)
			chat.expectAnswer("once its agent was gone", domain.TurnStateFailed, "The build", false)
			chat.expectReview("once the worker's agent was gone", domain.TurnStateRunning, "The change", domain.ActivityStatusRunning)
			if !chat.svc.HasLiveControllerForOwner(chat.owner()) {
				chat.startReviewer()
			}
			chat.reviewer.writeUpdate(finishedCommand("review-call"))
			chat.reviewer.writeUpdate(namedText("review-message", " is fine."))
			chat.waitForReview("the reviewer's work was lost", domain.TurnStateRunning, "The change is fine.", domain.ActivityStatusCompleted)
			chat.reviewer.endTurn()
			chat.waitForReview("the reviewer's turn never ended", domain.TurnStateCompleted, "The change is fine.", domain.ActivityStatusCompleted)
		})
	}
}

// Its own stop still ends a reviewer's turn.
func TestStoppingAReviewerEndsItsTurn(t *testing.T) {
	chat := newReviewedChat(t)
	if err := chat.svc.StopForOwner(t.Context(), chat.owner()); err != nil {
		t.Fatal(err)
	}
	if state, _, command := chat.review(); !state.Terminal() || command == domain.ActivityStatusRunning {
		t.Fatalf("once the reviewer was stopped its turn is %s and its command %s, want both ended", state, command)
	}
	chat.expectAnswer("once its reviewer was stopped", domain.TurnStateRunning, "The build", true)
}

// A reviewer's agent died while the service was not connected to it, so nothing
// told the service. Its worker's end ends its turn.
func TestEndingAWorkerEndsTheTurnOfItsGoneReviewer(t *testing.T) {
	for name, retire := range map[string]bool{"kill": false, "archive": true} {
		t.Run(name, func(t *testing.T) {
			chat := newReviewedChat(t)
			chat.stop()
			chat.start()
			chat.reviewer.killAgent()
			chat.expectReview("before its worker ended", domain.TurnStateRunning, "The change", domain.ActivityStatusRunning)
			if retire {
				if err := chat.st.CloseRetiredController(t.Context(), chat.session, time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
			}
			if err := chat.svc.Stop(t.Context(), chat.session); err != nil {
				t.Fatal(err)
			}
			if err := chat.svc.StopForOwner(t.Context(), chat.owner()); err != nil {
				t.Fatal(err)
			}
			chat.expectReview("once its worker ended", domain.TurnStateFailed, "The change", domain.ActivityStatusFailed)
		})
	}
}

// detachReviewer restarts the service without reconnecting the reviewer, whose
// agent goes on. It returns the hosts the service then asks to stop.
func (c *reviewedChat) detachReviewer() *[]domain.SessionID {
	c.t.Helper()
	stopped := &[]domain.SessionID{}
	c.stopHost = func(ctx context.Context, id domain.SessionID) error {
		*stopped = append(*stopped, id)
		return persistenthost.Shutdown(ctx, c.folder, string(id))
	}
	c.stop()
	c.start()
	return stopped
}

// A stop reaches the host of a reviewer the service is not connected to, and no other.
func TestStoppingADetachedReviewerStopsOnlyItsHost(t *testing.T) {
	chat := newReviewedChat(t)
	stopped := chat.detachReviewer()
	if err := chat.svc.StopForOwner(t.Context(), chat.owner()); err != nil {
		t.Fatal(err)
	}
	if want := []domain.SessionID{"review-" + testReview}; !slices.Equal(*stopped, want) {
		t.Fatalf("hosts told to stop = %q, want %q", *stopped, want)
	}
	if !chat.hostGone(chat.reviewer.session) {
		t.Fatal("the reviewer's host still runs")
	}
	chat.expectReview("once the reviewer was stopped", domain.TurnStateFailed, "The change", domain.ActivityStatusFailed)
	chat.writeUpdate(namedText("message-1", " passed"))
	chat.waitForAnswer("The build passed", true)
	chat.expectAnswer("once its reviewer was stopped", domain.TurnStateRunning, "The build passed", true)
}

// Without proof that its agent is gone, a reviewer may still be working.
func TestAReviewerNotProvenGoneKeepsItsTurn(t *testing.T) {
	for name, stopErr := range map[string]error{"the stop failed": errors.New("no answer"), "the stop was not confirmed": nil} {
		t.Run(name, func(t *testing.T) {
			chat := newReviewedChat(t)
			chat.detachReviewer()
			chat.stopHost = func(context.Context, domain.SessionID) error { return stopErr }
			chat.stop()
			chat.start()
			if err := chat.svc.StopForOwner(t.Context(), chat.owner()); err != nil {
				t.Fatal(err)
			}
			chat.expectReview("without proof", domain.TurnStateRunning, "The change", domain.ActivityStatusRunning)
			chat.startReviewer()
			chat.reviewer.writeUpdate(namedText("review-message", " is fine."))
			chat.waitForReview("the reviewer's work was lost", domain.TurnStateRunning, "The change is fine.", domain.ActivityStatusRunning)
		})
	}
}

// A service that stops for a restart leaves every agent running, connected or not.
func TestAServiceRestartStopsNoReviewer(t *testing.T) {
	chat := newReviewedChat(t)
	stopped := chat.detachReviewer()
	chat.svc.StopAll(t.Context())
	chat.start()
	chat.startReviewer()
	chat.svc.StopAll(t.Context())
	if len(*stopped) != 0 || chat.hostGone(chat.reviewer.session) || chat.hostGone(chat.session) {
		t.Fatalf("hosts told to stop = %q, want both agents left running", *stopped)
	}
	chat.expectReview("after the restarts", domain.TurnStateRunning, "The change", domain.ActivityStatusRunning)
}
