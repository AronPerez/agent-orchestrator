package cli

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

const (
	midTurnGoal  = "read the importer"
	midTurnAdded = "also add an exporter"
	midTurnReply = "the importer reads CSV"
)

var (
	midTurnSessionMessage = domain.WrapSessionDelivery("session-send:2", "[from repo-3] "+midTurnAdded)
	midTurnOwnMessage     = domain.WrapReportDelivery("report-batch:1", "worker repo-4 reported: done")
)

// statusAfter is what `ao task status` reads for id once later has passed.
func (l *terminalTaskLab) statusAfter(id taskID, later time.Duration) string {
	l.t.Helper()
	deps := Deps{ProcessAlive: func(int) bool { return true }, Now: func() time.Time { return time.Now().Add(later) }}
	out, _, _ := executeCLI(l.t, deps, "task", "status", id.String(), "--json")
	status, _ := decodeTaskResult(l.t, out)["status"].(string)
	return status
}

func (l *terminalTaskLab) requireOneTurn(request, followUps, reply string) {
	l.t.Helper()
	turns, err := l.store.ListTerminalTurns(context.Background(), l.id)
	if err != nil || len(turns) != 1 {
		l.t.Fatalf("turns = %+v, %v; want one", turns, err)
	}
	if got := turns[0]; got.UserRequest != request || got.FollowUps != followUps || got.AgentResponse != reply {
		l.t.Fatalf("turn = request %q, followUps %q, reply %q; want %q, %q, %q",
			got.UserRequest, got.FollowUps, got.AgentResponse, request, followUps, reply)
	}
}

// A terminal orchestrator that is busy on a goal gets another message. Claude
// Code repeats the running turn's prompt_id on it and reports that turn's reply
// at the first stop, whether it folds the message into the turn or answers it in
// a turn of its own after, so the running goal keeps that reply.
func TestTerminalTaskStatusKeepsARunningGoalWhenAnotherMessageArrives(t *testing.T) {
	for _, running := range []struct{ name, prompt, request string }{
		{"a person's goal", midTurnGoal, midTurnGoal},
		{"a session's goal", domain.WrapSessionDelivery("session-send:1", "[from repo-2] "+midTurnGoal), "[from repo-2] " + midTurnGoal},
	} {
		for _, second := range []struct{ name, prompt, followUps string }{
			{"a person's message", midTurnAdded, midTurnAdded},
			{"another session's message", midTurnSessionMessage, ""},
			{"AO's own message", midTurnOwnMessage, ""},
		} {
			for _, order := range []struct {
				name        string
				laterReplys []string
			}{
				{"folded into the turn", nil},
				{"queued as its own turn", []string{"added the exporter"}},
			} {
				t.Run(running.name+", then "+second.name+", "+order.name, func(t *testing.T) {
					lab := newTerminalTaskLab(t, domain.HarnessClaudeCode)
					goal, added := lab.goal(midTurnGoal), lab.goal(midTurnAdded)
					prompt := func(text string) {
						t.Helper()
						lab.hook("user-prompt-submit", map[string]string{"prompt": text, "prompt_id": "prompt-1"})
					}
					stop := func(reply string) {
						t.Helper()
						lab.hook("stop", map[string]string{"last_assistant_message": reply, "prompt_id": "prompt-1"})
					}
					require := func(moment, want string, later time.Duration) {
						t.Helper()
						if got := lab.statusAfter(goal, later); got != want {
							t.Fatalf("%s: running goal = %s, want %s", moment, got, want)
						}
					}
					prompt(running.prompt)
					time.Sleep(2 * time.Millisecond)
					prompt(second.prompt)
					require("during the turn", taskStatusRunning, 0)
					stop(midTurnReply)
					require("after the first stop", taskStatusDone, 0)
					require("past the settle time", taskStatusDone, taskTerminalNoReplySettle+time.Second)
					for _, reply := range order.laterReplys {
						stop(reply)
					}
					require("after the last stop", taskStatusDone, taskTerminalNoReplySettle+time.Second)
					lab.requireOneTurn(running.request, second.followUps, midTurnReply)
					// The second message still gets no turn of its own.
					if got := lab.statusAfter(added, taskTerminalNoReplySettle+time.Second); got != taskStatusStarting {
						t.Fatalf("goal sent mid-turn = %s, want starting", got)
					}
				})
			}
		}
	}
}

// A turn recorded before its prompt_id was stored has none, so a message that
// arrives during it is handled as before.
func TestTerminalTaskStatusTreatsATurnWithoutAPromptIDAsBefore(t *testing.T) {
	for name, second := range map[string]struct{ prompt, request, reply, status string }{
		"a person's message":        {midTurnAdded, midTurnGoal + "\n\n" + midTurnAdded, midTurnReply, taskStatusStarting},
		"another session's message": {midTurnSessionMessage, midTurnGoal, "", taskStatusNeedsInput},
		"AO's own message":          {midTurnOwnMessage, midTurnGoal, "", taskStatusNeedsInput},
	} {
		t.Run(name, func(t *testing.T) {
			lab := newTerminalTaskLab(t, domain.HarnessClaudeCode)
			goal := lab.goal(midTurnGoal)
			lab.hook("user-prompt-submit", map[string]string{"prompt": midTurnGoal})
			time.Sleep(2 * time.Millisecond)
			lab.hook("user-prompt-submit", map[string]string{"prompt": second.prompt, "prompt_id": "prompt-1"})
			lab.hook("stop", map[string]string{"last_assistant_message": midTurnReply, "prompt_id": "prompt-1"})
			if got := lab.statusAfter(goal, taskTerminalNoReplySettle+time.Second); got != second.status {
				t.Fatalf("running goal = %s, want %s", got, second.status)
			}
			lab.requireOneTurn(second.request, "", second.reply)
		})
	}
}
