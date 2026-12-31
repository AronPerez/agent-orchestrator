//go:build !windows

package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/review"
)

// newModelPasses has a reviewer whose agent is told its model and effort, and
// that has no chat yet.
func newModelPasses(t *testing.T) *reviewPasses {
	t.Helper()
	p := newReviewPasses(t)
	p.config.Probe = func(context.Context) error { return nil }
	p.config.SessionOptions = func(settings ports.ChatTurnSettings) []SessionOption {
		return []SessionOption{{ID: "model", Value: settings.Model}, {ID: "effort", Value: settings.Effort}}
	}
	p.stop()
	p.start()
	row, _, err := p.st.GetReviewByID(t.Context(), testReview)
	if err != nil {
		t.Fatal(err)
	}
	row.ProviderConversationID = ""
	if _, err := p.st.RestoreReviewLaunchState(t.Context(), row, row.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	return p
}

// ranOn returns the model and effort the agent had at each prompt it was sent.
func (p *reviewPasses) ranOn() (runs []string) {
	p.t.Helper()
	inbox, err := os.ReadFile(filepath.Join(p.reviewer.agent, "inbox"))
	if err != nil {
		p.t.Fatal(err)
	}
	current := map[string]string{}
	for line := range bytes.Lines(inbox) {
		var call struct {
			Method string `json:"method"`
			Params struct {
				Option string `json:"configId"`
				Value  string `json:"value"`
			} `json:"params"`
		}
		if json.Unmarshal(line, &call) != nil {
			continue
		}
		switch call.Method {
		case acpsdk.AgentMethodSessionSetConfigOption:
			current[call.Params.Option] = call.Params.Value
		case acpsdk.AgentMethodSessionPrompt:
			runs = append(runs, choice(current["model"], current["effort"]))
		}
	}
	return runs
}

func choice(model, effort string) string { return strings.TrimSpace(model + " " + effort) }

func (p *reviewPasses) wantRanOn(want ...string) {
	p.t.Helper()
	if got := p.ranOn(); !slices.Equal(got, want) {
		p.t.Fatalf("the agent ran on %q, want %q", got, want)
	}
}

// review asks for a review of head and has the agent finish it as its nth prompt.
func (p *reviewPasses) review(head string, nth int) domain.ReviewRun {
	p.t.Helper()
	run := p.ask(head)
	p.finish(run, nth)
	return run
}

func (p *reviewPasses) finish(run domain.ReviewRun, nth int) {
	p.t.Helper()
	p.waitForPrompt(nth)
	p.post(run)
	p.end(nth)
	eventually(p.t, "the reviewer's turn did not end", func() bool {
		states, _ := p.turns()
		return !slices.ContainsFunc(states, func(state domain.TurnState) bool { return !state.Terminal() })
	})
}

func (p *reviewPasses) pickOnPage(model string) {
	p.t.Helper()
	if _, err := p.svc.SetTurnSettingsForOwner(p.t.Context(), p.owner(), domain.ConversationSettings{Model: model}); err != nil {
		p.t.Fatal(err)
	}
}

// askAsAPerson has a person write in the reviewer's chat, as the agent's nth prompt.
func (p *reviewPasses) askAsAPerson(nth int) {
	p.t.Helper()
	if _, err := p.svc.SendForOwner(p.t.Context(), p.owner(), ports.ChatUserMessage{Text: "Why?", Origin: domain.MessageOriginHuman, ClientMessageID: "person-1"}); err != nil {
		p.t.Fatal(err)
	}
	p.waitForPrompt(nth)
}

func (p *reviewPasses) wantRecorded(run domain.ReviewRun, want string) {
	p.t.Helper()
	stored, _, err := p.st.GetReviewRun(p.t.Context(), run.ID)
	if err != nil {
		p.t.Fatal(err)
	}
	if got := choice(stored.ReviewerModel, stored.ReviewerEffort); got != want {
		p.t.Errorf("the review of %s records %q, want %q", stored.TargetSHA, got, want)
	}
}

// chatIsOn returns the model and effort the reviewer's chat is set to.
func (p *reviewPasses) chatIsOn(reviewID string) string {
	p.t.Helper()
	conversation, err := p.st.ConversationForReview(p.t.Context(), reviewID)
	if err != nil {
		p.t.Fatal(err)
	}
	return choice(conversation.Settings.Model, conversation.Settings.ReasoningEffort)
}

// runOf returns the review that was asked for head.
func (p *reviewPasses) runOf(head string) domain.ReviewRun {
	p.t.Helper()
	runs, err := p.st.ListReviewRunsBySession(p.t.Context(), p.session)
	if err != nil {
		p.t.Fatal(err)
	}
	at := slices.IndexFunc(runs, func(run domain.ReviewRun) bool { return run.TargetSHA == head })
	if at < 0 {
		p.t.Fatalf("no review of %s", head)
	}
	return runs[at]
}

func (p *reviewPasses) loseTheAgent() {
	p.t.Helper()
	p.reviewer.killAgent()
	eventually(p.t, "the service kept the dead reviewer's chat", func() bool { return !p.ReviewChatAlive(testReview) })
}

// The next review runs on what it records, whatever happened to the reviewer or its
// saved model and effort since the last one.
func TestReviewRunsOnTheModelItRecords(t *testing.T) {
	restart := func(p *reviewPasses) {
		p.stop()
		p.start()
		if err := p.engine.RecoverChatReviewers(p.t.Context()); err != nil {
			p.t.Fatal(err)
		}
	}
	pick := func(p *reviewPasses) { p.pickOnPage("model-c") }
	for name, tc := range map[string]struct {
		first, saved [2]string
		between      func(p *reviewPasses)
		want         string
		// ran is what the agent has when that is not what the review records.
		ran      string
		newAgent bool
	}{
		"another model":                          {first: [2]string{"model-a"}, saved: [2]string{"model-b"}, want: "model-b"},
		"another model after a restart":          {first: [2]string{"model-a"}, saved: [2]string{"model-b"}, want: "model-b", between: restart},
		"another model after its agent died":     {first: [2]string{"model-a"}, saved: [2]string{"model-b"}, want: "model-b", between: (*reviewPasses).loseTheAgent, newAgent: true},
		"a first model":                          {saved: [2]string{"model-b"}, want: "model-b"},
		"a first model after one picked on page": {saved: [2]string{"model-b"}, want: "model-b", between: pick},
		"no model any more":                      {first: [2]string{"model-a"}, want: "model-a"},
		"picked on its page":                     {first: [2]string{"model-a"}, saved: [2]string{"model-a"}, want: "model-a", between: pick},
		"picked on its page, none saved":         {want: "model-c", between: pick},
		"another effort":                         {first: [2]string{"model-a", "low"}, saved: [2]string{"model-a", "high"}, want: "model-a high"},
		"another effort after a restart":         {first: [2]string{"model-a", "low"}, saved: [2]string{"model-a", "high"}, want: "model-a high", between: restart},
		"another model and effort":               {first: [2]string{"model-a", "low"}, saved: [2]string{"model-b", "high"}, want: "model-b high"},
		"no effort any more":                     {first: [2]string{"model-a", "low"}, saved: [2]string{"model-a"}, want: "model-a low"},
		// This agent keeps its effort when it is told none, as Claude Code does.
		"another model without an effort": {first: [2]string{"model-a", "low"}, saved: [2]string{"model-b"}, want: "model-b", ran: "model-b low"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newModelPasses(t)
			p.model, p.effort = tc.first[0], tc.first[1]
			first := choice(p.model, p.effort)
			p.wantRecorded(p.review("sha1", 1), first)
			p.wantRanOn(first)
			if tc.between != nil {
				tc.between(p)
			}
			p.model, p.effort = tc.saved[0], tc.saved[1]
			nth := 2
			if tc.newAgent {
				nth = 1
			}
			p.wantRecorded(p.review("sha2", nth), tc.want)
			ran := tc.want
			if tc.ran != "" {
				ran = tc.ran
			}
			if got := p.ranOn(); got[nth-1] != ran {
				t.Errorf("the second review ran on %q, want %q", got[nth-1], ran)
			}
		})
	}
}

// A review asked for while another one runs changes nothing and records what the
// reviewer is on by now, not what its first review ran on.
func TestReviewAskedForDuringAnotherKeepsItsModel(t *testing.T) {
	p := newModelPasses(t)
	p.model = "model-a"
	p.review("sha1", 1)
	p.model = "model-b"
	second := p.ask("sha2")
	p.waitForPrompt(2)
	p.model = "model-c"
	third := p.ask("sha3")
	p.wantRecorded(second, "model-b")
	p.wantRecorded(third, "model-b")
	p.end(2)
	p.finish(third, 3)
	p.wantRecorded(p.review("sha4", 4), "model-c")
	p.wantRanOn("model-a", "model-b", "model-b", "model-c")
}

// A model chosen for one review starts another conversation, as before. The next
// ordinary review goes back to the saved one in it.
func TestReviewAfterOneWithItsOwnModelGoesBack(t *testing.T) {
	p := newModelPasses(t)
	p.model = "model-a"
	p.review("sha1", 1)
	p.reviewer.agent, p.head = t.TempDir(), "sha2"
	result, err := p.engine.TriggerWithOptions(t.Context(), p.session, review.TriggerOptions{Config: domain.AgentConfig{Model: "model-b"}})
	if err != nil {
		t.Fatal(err)
	}
	p.finish(result.Run, 1)
	p.wantRecorded(result.Run, "model-b")
	p.wantRecorded(p.review("sha3", 2), "model-a")
	p.wantRanOn("model-b", "model-a")
}

// A person's own turn in the reviewer's chat goes on as it is.
func TestReviewWithAnotherModelLeavesAPersonsTurnAlone(t *testing.T) {
	p := newModelPasses(t)
	p.model = "model-a"
	p.review("sha1", 1)
	p.askAsAPerson(2)
	p.model = "model-b"
	run := p.ask("sha2")
	p.wantRecorded(run, "model-b")
	p.waitForTurns([]domain.TurnState{domain.TurnStateCompleted, domain.TurnStateRunning, domain.TurnStateQueued}, nil)
	inbox, err := os.ReadFile(filepath.Join(p.reviewer.agent, "inbox"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(inbox, []byte("model-b")) {
		t.Fatal("the agent was told the new model while a person's turn runs")
	}
	p.end(2)
	p.finish(run, 3)
	p.wantRanOn("model-a", "model-a", "model-b")
}

// A review cancelled while it is prepared leaves the chat as it was: connected, with
// its handle, on its model.
func TestReviewCancelledWhileItIsPreparedKeepsTheChatsModel(t *testing.T) {
	p := newModelPasses(t)
	p.model = "model-a"
	p.review("sha1", 1)
	handle := p.storedHandle()
	p.model, p.head = "model-b", "sha2"
	p.preparing = func() {
		if _, err := p.engine.Cancel(t.Context(), p.session); err != nil {
			t.Error(err)
		}
	}
	_, _ = p.engine.TriggerWithOptions(t.Context(), p.session, review.TriggerOptions{})
	if run := p.runOf("sha2"); run.Status != domain.ReviewRunCancelled {
		t.Fatalf("the cancelled review is %s", run.Status)
	}
	if got := p.chatIsOn(testReview); got != "model-a" {
		t.Errorf("the chat is on %q, want model-a", got)
	}
	if got := p.storedHandle(); handle == "" || got != handle || !p.ReviewChatAlive(testReview) {
		t.Errorf("the reviewer's handle went from %q to %q, connected = %v", handle, got, p.ReviewChatAlive(testReview))
	}
	p.wantRecorded(p.review("sha3", 2), "model-b")
	p.wantRanOn("model-a", "model-b")
}

// A review whose model cannot be set does not run on the old one: it fails, and the
// next one gets the saved model.
func TestReviewWhoseModelCannotBeSetFails(t *testing.T) {
	for name, at := range map[string]func(p *reviewPasses, lose func()){
		"the agent is gone before the change": func(p *reviewPasses, lose func()) { p.preparing = lose },
		"the agent is gone after the change":  func(p *reviewPasses, lose func()) { p.sending = lose },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newModelPasses(t)
			p.model = "model-a"
			p.review("sha1", 1)
			p.model, p.head = "model-b", "sha2"
			at(p, p.loseTheAgent)
			if _, err := p.engine.TriggerWithOptions(t.Context(), p.session, review.TriggerOptions{}); err == nil {
				t.Error("the review was started")
			}
			p.sending = nil
			if run := p.runOf("sha2"); run.Status != domain.ReviewRunFailed {
				t.Fatalf("the review is %s, want failed", run.Status)
			}
			p.wantRecorded(p.review("sha3", 1), "model-b")
			p.wantRanOn("model-b")
		})
	}
}

// A model that is turned down before it reaches the agent leaves the chat connected and
// on its own model. The review does not run on that one either.
func TestReviewWhoseModelIsTurnedDownFails(t *testing.T) {
	p := newModelPasses(t)
	p.config.ValidateTurnSettings = func(_ ports.PermissionMode, settings ports.ChatTurnSettings) error {
		if settings.Model == refusedModel {
			return errors.New("not a model for this agent")
		}
		return nil
	}
	p.stop()
	p.start()
	p.model = "model-a"
	p.review("sha1", 1)
	p.model, p.head = refusedModel, "sha2"
	if _, err := p.engine.TriggerWithOptions(t.Context(), p.session, review.TriggerOptions{}); err == nil || !strings.Contains(err.Error(), "not a model for this agent") {
		t.Errorf("got %v, want to hear why the model was turned down", err)
	}
	if run := p.runOf("sha2"); run.Status != domain.ReviewRunFailed {
		t.Fatalf("the review is %s, want failed", run.Status)
	}
	if got := p.chatIsOn(testReview); got != "model-a" || !p.ReviewChatAlive(testReview) {
		t.Errorf("the chat is on %q, connected = %v; want it connected on model-a", got, p.ReviewChatAlive(testReview))
	}
	p.model = "model-b"
	p.wantRecorded(p.review("sha3", 2), "model-b")
	p.wantRanOn("model-a", "model-b")
}

// A model the agent refuses fails that review, and the next one runs on another saved
// model, also after the agent died. The chat goes back to the model it had, unless
// the review had to wait and was refused only when its turn came.
func TestReviewWithARefusedModelFails(t *testing.T) {
	for name, tc := range map[string]struct {
		waits, died bool
		chat        string
	}{
		"at once":                                     {chat: "model-a"},
		"at once, then its agent died":                {chat: "model-a", died: true},
		"behind a person's turn":                      {chat: refusedModel, waits: true},
		"behind a person's turn, then its agent died": {chat: refusedModel, waits: true, died: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newModelPasses(t)
			p.model = "model-a"
			p.review("sha1", 1)
			next := 2
			if tc.waits {
				p.askAsAPerson(next)
				next++
			}
			p.model, p.head = refusedModel, "sha2"
			_, err := p.engine.TriggerWithOptions(t.Context(), p.session, review.TriggerOptions{})
			if tc.waits {
				p.end(2)
			} else if err == nil || !strings.Contains(err.Error(), "refused the model") {
				t.Errorf("got %v, want to hear that the agent refused the model", err)
			}
			eventually(t, "the refused review did not fail", func() bool { return p.runOf("sha2").Status == domain.ReviewRunFailed })
			if got := p.chatIsOn(testReview); got != tc.chat {
				t.Errorf("the chat is on %q, want %q", got, tc.chat)
			}
			if tc.died {
				p.loseTheAgent()
				next = 1
			}
			p.model = "model-b"
			run := p.ask("sha3")
			p.wantRecorded(run, "model-b")
			p.waitForPrompt(next)
			if got := p.ranOn(); got[next-1] != "model-b" {
				t.Errorf("the next review ran on %q, want model-b", got[next-1])
			}
		})
	}
}

// Another saved agent is another reviewer: its review starts a new conversation on
// the saved model, and the first reviewer's chat keeps its own.
func TestReviewByAnotherAgentStartsANewConversation(t *testing.T) {
	p := newModelPasses(t)
	p.model = "model-a"
	first := p.review("sha1", 1)
	p.agent, p.model = domain.ReviewerCodex, "model-b"
	second := p.ask("sha2")
	t.Cleanup(func() { _ = persistenthost.Shutdown(context.Background(), p.folder, "review-"+second.ReviewID) })
	p.wantRecorded(second, "model-b")
	if second.ReviewID == first.ReviewID {
		t.Fatal("the other agent's review went to the first reviewer")
	}
	for id, want := range map[string]string{first.ReviewID: "model-a", second.ReviewID: "model-b"} {
		if got := p.chatIsOn(id); got != want {
			t.Errorf("reviewer %s is on %q, want %q", id, got, want)
		}
	}
}
