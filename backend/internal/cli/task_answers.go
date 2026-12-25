package cli

import (
	"slices"
	"strings"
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

// sentTo returns the messages the turn at i was sent. A retry was sent what the
// turn it retried was.
func (conv *taskConversation) sentTo(i int) []taskMessage {
	turnID := conv.Turns[i].ID
	for at := i; at >= 0 && conv.Turns[at].RetryOfTurnID != ""; at = conv.findTurn(turnID) {
		turnID = conv.Turns[at].RetryOfTurnID
	}
	var sent []taskMessage
	for _, msg := range conv.Messages {
		if msg.TurnID == turnID && msg.Role == "user" {
			sent = append(sent, msg)
		}
	}
	return sent
}

// onlyAnswers reports a turn sent nothing but answers.
func (conv *taskConversation) onlyAnswers(i int) bool {
	sent := conv.sentTo(i)
	return len(sent) > 0 && !slices.ContainsFunc(sent, func(msg taskMessage) bool { return !conv.isAnswer(msg) })
}

// isGoalTurn reports a turn that was not sent only worker reports and answers.
func (conv *taskConversation) isGoalTurn(i int) bool {
	sent := conv.sentTo(i)
	return len(sent) == 0 || slices.ContainsFunc(sent, func(msg taskMessage) bool {
		return !strings.HasPrefix(msg.ClientMessageID, reportDeliveryPrefix) && !conv.isAnswer(msg)
	})
}

// takesLateAnswer reports a turn that was sent the answer to a late question.
func (conv *taskConversation) takesLateAnswer(i int) bool {
	return slices.ContainsFunc(conv.sentTo(i), func(msg taskMessage) bool {
		asked, _ := conv.askedIn(msg)
		return asked != ""
	})
}

// askerOf returns the turn whose late question or team request the turn at i
// answers, or -1.
func (conv *taskConversation) askerOf(i int) int {
	for _, msg := range conv.sentTo(i) {
		if asked, _ := conv.askedIn(msg); asked != "" {
			return conv.findTurn(asked)
		}
		if call, ok := conv.teamCall(msg); ok {
			return conv.findTurn(call.OriginTurnID)
		}
	}
	return -1
}

// answeredGoal returns the goal that a late answer running, else waiting, is
// for, and the answer's turn. It is the turn that asked, back through any
// answers that asked again.
func (conv *taskConversation) answeredGoal() (goal, answer int, ok bool) {
	for _, state := range []string{"running", "queued"} {
		for i := len(conv.Turns) - 1; i >= 0; i-- {
			if conv.Turns[i].State != state || !conv.takesLateAnswer(i) {
				continue
			}
			goal := i
			for conv.onlyAnswers(goal) {
				asker := conv.askerOf(goal)
				if asker < 0 {
					break
				}
				goal = asker
			}
			// A worker report's turn can ask too, and is no goal.
			if conv.isGoalTurn(goal) {
				return goal, i, true
			}
		}
	}
	return 0, 0, false
}

// standIn returns the goal a session's latest read takes instead of the turn at
// latest, for a late answer not yet acted on. A turn that runs comes first, and
// so does a newer one that waits to, unless the answer's turn waits for the
// user, which only its own goal shows.
func (conv *taskConversation) standIn(latest int) (int, bool) {
	goal, answer, ok := conv.answeredGoal()
	if !ok {
		return 0, false
	}
	switch conv.Turns[latest].State {
	case "running":
		return 0, false
	case "queued":
		if !conv.waitsForUser(conv.Turns[answer].ID) {
			return 0, false
		}
	}
	return goal, true
}

// waitsForUser reports a turn with an approval or question of its own still open.
func (conv *taskConversation) waitsForUser(turnID string) bool {
	return slices.ContainsFunc(conv.Activities, func(act taskActivity) bool {
		return (act.ActivityKind == "approval" || act.ActivityKind == "user_input") && act.Status == "pending" && act.TurnID == turnID
	})
}
