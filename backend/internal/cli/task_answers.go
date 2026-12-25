package cli

import (
	"slices"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// A question answered after the call that asked stopped waiting is sent on as a
// message. Its turn continues the goal that asked, as a team answer's turn does.

// askedIn returns the turn that asked the question msg answers, and that
// question. Only an answer given after the asking call stopped waiting is a
// message. A question no turn holds, as ask_user's are, was asked by the last
// turn to start before it. The chat API gives whole seconds, so a turn of the
// same second started after it: an agent takes longer than that to ask.
func (conv *taskConversation) askedIn(msg taskMessage) (string, taskActivity) {
	request, ok := ports.ChatInputAnswerRequestID(msg.ClientMessageID)
	if !ok || msg.Role != "user" {
		return "", taskActivity{}
	}
	i := slices.IndexFunc(conv.Activities, func(act taskActivity) bool { return act.RequestID == request })
	if i < 0 {
		return "", taskActivity{}
	}
	question := conv.Activities[i]
	asked, askedStart := question.TurnID, time.Time{}
	if asked == "" {
		for _, turn := range conv.Turns {
			if turn.StartedAt != nil && turn.StartedAt.Before(question.CreatedAt) && !turn.StartedAt.Before(askedStart) {
				asked, askedStart = turn.ID, *turn.StartedAt
			}
		}
	}
	return asked, question
}

// isAnswer reports a message that answers a team request or a late question of
// a turn: it continues that goal and is never a new one.
func (conv *taskConversation) isAnswer(msg taskMessage) bool {
	asked, _ := conv.askedIn(msg)
	return asked != "" || conv.isTeamAnswer(msg)
}

// unretried returns the turn that the retries ending at turnID began from.
func (conv *taskConversation) unretried(turnID string) string {
	for i := conv.findTurn(turnID); i >= 0 && conv.Turns[i].RetryOfTurnID != ""; i = conv.findTurn(turnID) {
		turnID = conv.Turns[i].RetryOfTurnID
	}
	return turnID
}

// onlyAnswers reports a turn sent nothing but answers, or a retry of one.
func (conv *taskConversation) onlyAnswers(turnID string) bool {
	found, sent := false, conv.unretried(turnID)
	for _, msg := range conv.Messages {
		if msg.TurnID == sent && msg.Role == "user" {
			if !conv.isAnswer(msg) {
				return false
			}
			found = true
		}
	}
	return found
}

// askerOf returns the turn whose late question the turn at i answers, or -1.
func (conv *taskConversation) askerOf(i int) int {
	sent := conv.unretried(conv.Turns[i].ID)
	for _, msg := range conv.Messages {
		if msg.TurnID != sent {
			continue
		}
		if asked, _ := conv.askedIn(msg); asked != "" {
			return conv.findTurn(asked)
		}
	}
	return -1
}

// answeredGoal returns the goal that a late answer running, else waiting, is for:
// the turn that asked, back through answers that asked again.
func (conv *taskConversation) answeredGoal() (int, bool) {
	for _, state := range []string{"running", "queued"} {
		for i := len(conv.Turns) - 1; i >= 0; i-- {
			if conv.Turns[i].State != state {
				continue
			}
			goal := i
			for conv.onlyAnswers(conv.Turns[goal].ID) {
				asker := conv.askerOf(goal)
				if asker < 0 {
					break
				}
				goal = asker
			}
			if goal != i {
				return goal, true
			}
		}
	}
	return 0, false
}
