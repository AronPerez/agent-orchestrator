//go:build !windows

package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/review"
)

// reviewPasses asks the review engine for passes of a reviewedChat's reviewer.
type reviewPasses struct {
	*reviewedChat
	reviewerChats
	chatReviewers
	engine *review.Engine
	model  string
	head   string
}

func newReviewPasses(t *testing.T) *reviewPasses {
	t.Helper()
	worker := newHostedTurn(t)
	hostID := domain.SessionID("review-" + testReview)
	chat := &reviewedChat{hostedChat: worker, reviewer: &hostedChat{
		turnlessChat: &turnlessChat{t: t, st: worker.st, session: hostID, folder: worker.folder, hostGone: worker.hostGone},
		agent:        t.TempDir(),
	}}
	chat.config.ReadOnly = func(LaunchConfig) ReadOnlySession { return ReadOnlySession{} }
	launchWorker := chat.config.Launch
	chat.config.Launch = func(ctx context.Context, cfg LaunchConfig) (Launch, error) {
		if !cfg.ReadOnly {
			return launchWorker(ctx, cfg)
		}
		return Launch{
			Command: os.Args[0], Args: []string{"-test.run=^TestScriptedAgent$"},
			Env: map[string]string{"AO_TEST_SCRIPTED_AGENT": chat.reviewer.agent},
		}, nil
	}
	t.Cleanup(func() { _ = persistenthost.Shutdown(context.Background(), chat.folder, string(hostID)) })
	now := time.Now().UTC()
	if err := chat.st.UpsertProject(t.Context(), domain.ProjectRecord{ID: testReviewProject, Path: chat.folder, RegisteredAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := chat.st.UpsertReview(t.Context(), domain.Review{
		ID: testReview, SessionID: chat.session, ProjectID: testReviewProject, Harness: domain.ReviewerHarness(chat.config.Harness),
		InterfaceMode: domain.ReviewerInterfaceChat, ProviderConversationID: "provider-session", CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	chat.stop()
	chat.start()
	p := &reviewPasses{reviewedChat: chat, reviewerChats: reviewerChats{chat: chat}, chatReviewers: chatReviewers{chatReviewer{harness: chat.config.Harness}}}
	p.engine = review.New(review.Deps{
		Store: p.st, Sessions: p, PRs: p, Projects: p.st,
		Launcher: review.NewLauncher(p, nil, p.folder, review.WithReviewerChat(p)),
	})
	return p
}

func (p *reviewPasses) GetSession(ctx context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	worker, ok, err := projectWorker{p.reviewedChat}.GetSession(ctx, id)
	worker.ReviewerHarness, worker.ReviewerConfig = domain.ReviewerHarness(p.config.Harness), domain.AgentConfig{Model: p.model}
	return worker, ok, err
}

func (p *reviewPasses) ListPRsBySession(context.Context, domain.SessionID) ([]domain.PullRequest, error) {
	return []domain.PullRequest{{URL: "https://github.com/o/r/pull/1", Number: 1, HeadSHA: p.head}}, nil
}

func (p *reviewPasses) Reviewer(domain.ReviewerHarness) (ports.Reviewer, bool) { return p, true }

func (p *reviewPasses) ReviewMessage(_ context.Context, inv ports.ReviewInvocation) (string, error) {
	return inv.Prompt, nil
}

func (p *reviewPasses) PreflightReviewChat(context.Context, domain.AgentHarness, string) error {
	return nil
}

func (p *reviewPasses) StartReviewChat(ctx context.Context, start review.ReviewerChatStart) (string, error) {
	id, err := p.RestoreReviewChat(ctx, start)
	if err != nil {
		return "", err
	}
	return id, p.SendReviewChat(ctx, start.ReviewID, start.Prompt, start.BatchID)
}

func (p *reviewPasses) SendReviewChat(ctx context.Context, _, message, batch string) error {
	_, err := p.svc.SendForOwner(ctx, p.owner(), ports.ChatUserMessage{
		Text: message, Origin: domain.MessageOriginDaemon, ClientMessageID: review.BatchMessageID(batch),
	})
	return err
}

func (p *reviewPasses) ask(head string) domain.ReviewRun {
	p.t.Helper()
	p.head = head
	result, err := p.engine.TriggerWithOptions(p.t.Context(), p.session, review.TriggerOptions{})
	if err != nil || !result.Created {
		p.t.Fatalf("ask for a review of %s: created %v, %v", head, result.Created, err)
	}
	return result.Run
}

// post is the review the agent posts itself, apart from its chat.
func (p *reviewPasses) post(run domain.ReviewRun) {
	p.t.Helper()
	ended := time.Now().UTC()
	moved, err := p.st.TransitionReviewRun(p.t.Context(), run.ID, []domain.ReviewRunStatus{domain.ReviewRunLaunching, domain.ReviewRunRunning},
		domain.ReviewRunCompleted, domain.ReviewRunPatch{Verdict: domain.VerdictApproved, EndedAt: &ended})
	if err != nil || !moved {
		stored, _, _ := p.st.GetReviewRun(p.t.Context(), run.ID)
		p.t.Fatalf("post the review of a run that is %s: %v, %v", stored.Status, moved, err)
	}
}

// prompts returns the requests of the prompts the reviewer's agent was sent.
func (p *reviewPasses) prompts() (ids []json.RawMessage) {
	p.t.Helper()
	inbox, err := os.ReadFile(filepath.Join(p.reviewer.agent, "inbox"))
	if err != nil {
		p.t.Fatal(err)
	}
	for line := range bytes.Lines(inbox) {
		var call struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(line, &call) == nil && call.Method == acpsdk.AgentMethodSessionPrompt {
			ids = append(ids, call.ID)
		}
	}
	return ids
}

func (p *reviewPasses) waitForPrompt(nth int) {
	p.t.Helper()
	eventually(p.t, "the agent never got prompt "+strconv.Itoa(nth), func() bool { return len(p.prompts()) == nth })
}

// write adds text to the message with which the agent answers its nth prompt.
func (p *reviewPasses) write(nth int, text string) {
	p.t.Helper()
	p.reviewer.writeUpdate(namedText("review-"+strconv.Itoa(nth), text))
}

func (p *reviewPasses) end(nth int) {
	p.t.Helper()
	p.reviewer.write(map[string]any{"id": p.prompts()[nth-1], "result": map[string]any{"stopReason": "end_turn"}})
}

// turns returns the state of each of the reviewer's turns and its texts.
func (p *reviewPasses) turns() (states []domain.TurnState, texts []string) {
	p.t.Helper()
	conversation, err := p.st.ConversationForReview(context.Background(), testReview)
	if err != nil {
		p.t.Fatal(err)
	}
	snapshot, err := p.st.LoadConversationSnapshot(context.Background(), conversation.ID)
	if err != nil {
		p.t.Fatal(err)
	}
	for _, turn := range snapshot.Turns {
		states = append(states, turn.State)
	}
	for _, message := range snapshot.Messages {
		if message.Role == domain.MessageRoleAssistant {
			texts = append(texts, message.Text)
		}
	}
	return states, texts
}

func (p *reviewPasses) waitForTurns(states []domain.TurnState, texts []string) {
	p.t.Helper()
	var gotStates []domain.TurnState
	var gotTexts []string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if gotStates, gotTexts = p.turns(); slices.Equal(gotStates, states) && slices.Equal(gotTexts, texts) {
			return
		}
	}
	p.t.Fatalf("the reviewer's turns are %q with %q, want %q with %q", gotStates, gotTexts, states, texts)
}

// A review asked for with another model goes to the reviewer's live chat. The
// store used to refuse all that chat then reported, so the turn ran for good and
// the next review waited behind it.
func TestReviewWithAnotherModelIsRecordedAndEnds(t *testing.T) {
	const done, running, queued = domain.TurnStateCompleted, domain.TurnStateRunning, domain.TurnStateQueued
	for name, between := range map[string]func(p *reviewPasses){
		"while the service runs": func(*reviewPasses) {},
		"across a restart": func(p *reviewPasses) {
			p.stop()
			p.start()
			if err := p.engine.RecoverChatReviewers(p.t.Context()); err != nil {
				p.t.Fatalf("reconnect the reviewer: %v", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			passes := newReviewPasses(t)
			passes.model = "model-a"
			passes.post(passes.ask("sha1"))
			passes.waitForPrompt(1)
			passes.write(1, "One ")
			passes.waitForTurns([]domain.TurnState{running}, []string{"One "})

			// The first review is posted, but its turn has not ended yet.
			passes.model = "model-b"
			passes.post(passes.ask("sha2"))
			passes.waitForTurns([]domain.TurnState{running, queued}, []string{"One "})
			passes.write(1, "finding.")
			passes.end(1)
			passes.waitForPrompt(2)
			passes.write(2, "Fixed")
			passes.waitForTurns([]domain.TurnState{done, running}, []string{"One finding.", "Fixed"})
			between(passes)
			passes.write(2, " now.")
			passes.end(2)
			passes.waitForTurns([]domain.TurnState{done, done}, []string{"One finding.", "Fixed now."})

			passes.post(passes.ask("sha3"))
			passes.waitForPrompt(3)
			passes.write(3, "Still fine.")
			passes.end(3)
			passes.waitForTurns([]domain.TurnState{done, done, done}, []string{"One finding.", "Fixed now.", "Still fine."})
		})
	}
}

// A reviewer whose agent died gets a new chat, which owns the review from then on.
func TestReviewAfterTheReviewersAgentDiedGetsANewGeneration(t *testing.T) {
	passes := newReviewPasses(t)
	generation := func() string {
		row, _, err := passes.st.GetReviewByID(t.Context(), testReview)
		if err != nil {
			t.Fatal(err)
		}
		return row.ControllerGeneration
	}
	passes.model = "model-a"
	passes.post(passes.ask("sha1"))
	passes.waitForPrompt(1)
	passes.write(1, "One finding.")
	passes.end(1)
	passes.waitForTurns([]domain.TurnState{domain.TurnStateCompleted}, []string{"One finding."})
	before := generation()
	passes.reviewer.killAgent()
	eventually(t, "the service kept the dead reviewer's chat", func() bool { return !passes.ReviewChatAlive(testReview) })

	passes.model = "model-b"
	passes.post(passes.ask("sha2"))
	if after := generation(); before == "" || after == "" || after == before {
		t.Fatalf("generation %q became %q, want a new one", before, after)
	}
	passes.waitForPrompt(1)
	passes.reviewer.writeUpdate(namedText("review-2", "Fixed."))
	passes.end(1)
	passes.waitForTurns([]domain.TurnState{domain.TurnStateCompleted, domain.TurnStateCompleted}, []string{"One finding.", "Fixed."})
}

// A live chat that lost its review to another controller says so once.
func TestDisownedReviewerChatIsLoggedOnce(t *testing.T) {
	passes := newReviewPasses(t)
	log := &syncBuffer{}
	passes.log = log
	passes.stop()
	passes.start()
	passes.ask("sha1")
	passes.waitForPrompt(1)
	passes.write(1, "One finding.")
	passes.waitForTurns([]domain.TurnState{domain.TurnStateRunning}, []string{"One finding."})
	const refused = "reviewer chat events are refused"
	if got := log.String(); strings.Contains(got, refused) {
		t.Fatalf("a chat that owns its review was logged as refused:\n%s", got)
	}
	if claimed, err := passes.st.ClaimReviewChatController(t.Context(), testReview, "provider-session", "another-controller", time.Now().UTC()); err != nil || !claimed {
		t.Fatalf("claim the review: %v, %v", claimed, err)
	}
	passes.reviewer.writeUpdate(runningCommand("review-call"))
	eventually(t, "the refused events were never logged", func() bool { return strings.Contains(log.String(), refused) })
	passes.reviewer.writeUpdate(finishedCommand("review-call"))
	passes.end(1)
	time.Sleep(200 * time.Millisecond)
	if got := strings.Count(log.String(), refused); got != 1 {
		t.Fatalf("logged %d times, want once:\n%s", got, log)
	}
}
