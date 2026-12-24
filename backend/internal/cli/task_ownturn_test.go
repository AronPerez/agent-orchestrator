package cli

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A goal that arrives while the orchestrator answers one of AO's own messages
// did not open that turn, so that turn's reply is not the goal's: a further
// report ends the goal's record, as it does for a turn without a prompt id.
func TestTerminalTaskStatusDoesNotReadDoneFromAnOwnMessagesTurn(t *testing.T) {
	const goalText = "add an exporter"
	for _, ids := range []struct{ name, earlier, running string }{
		{"no prompt ids", "", ""},
		{"with prompt ids", "prompt-0", "prompt-1"},
	} {
		for _, turn := range []struct {
			name       string
			earlier    bool
			beforeGoal []string
		}{
			{name: "then another report"},
			{name: "after an earlier turn, then another report", earlier: true},
			{name: "after a goal another message closed, then another report", beforeGoal: []string{midTurnGoal, midTurnSessionMessage}},
		} {
			t.Run(ids.name+", "+turn.name, func(t *testing.T) {
				lab := newTerminalTaskLab(t, domain.HarnessClaudeCode)
				prompt := func(id, text string) {
					t.Helper()
					lab.hook("user-prompt-submit", map[string]string{"prompt": text, "prompt_id": id})
				}
				stop := func(id, reply string) {
					t.Helper()
					lab.hook("stop", map[string]string{"last_assistant_message": reply, "prompt_id": id})
				}
				if turn.earlier {
					prompt(ids.earlier, "say hello")
					stop(ids.earlier, "hello")
				}
				prompt(ids.running, midTurnOwnMessage)
				for _, text := range turn.beforeGoal {
					prompt(ids.running, text)
				}
				time.Sleep(2 * time.Millisecond)
				goal := lab.goal(goalText)
				prompt(ids.running, goalText)
				prompt(ids.running, midTurnOwnMessage)
				stop(ids.running, "noted the worker's report")
				if got := lab.statusAfter(goal, taskTerminalNoReplySettle+time.Second); got != taskStatusNeedsInput {
					t.Errorf("goal = %s, want needs_input", got)
				}
				// History shows only turns somebody asked for.
				turns, err := lab.store.ListTerminalTurns(context.Background(), lab.id)
				if err != nil {
					t.Fatal(err)
				}
				for _, stored := range turns {
					if stored.UserRequest == "" {
						t.Errorf("history holds a turn with no request: %+v", turns)
					}
				}
			})
		}
	}
}
