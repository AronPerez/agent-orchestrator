package cli

import (
	"slices"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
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
	return conv.questionTurn(question), question
}

func (conv *taskConversation) questionTurn(question taskActivity) string {
	asked, askedStart := question.TurnID, time.Time{}
	if asked == "" {
		for _, turn := range conv.Turns {
			if turn.StartedAt != nil && turn.StartedAt.Before(question.CreatedAt) && !turn.StartedAt.Before(askedStart) {
				asked, askedStart = turn.ID, *turn.StartedAt
			}
		}
	}
	return asked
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

// takesAnswer reports a turn that is part of an earlier goal for the answer it
// was sent: to a late question, or to a team request.
func (conv *taskConversation) takesAnswer(i int) bool {
	return slices.ContainsFunc(conv.sentTo(i), func(msg taskMessage) bool {
		if asked, _ := conv.askedIn(msg); asked != "" {
			return true
		}
		call, ok := conv.teamCall(msg)
		entry, _ := answerEntry(msg)
		return ok && call.answeredBy(entry) && !staleAnswer(msg)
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

// answeredGoal returns the goal that an answer is for, and the answer's turn:
// the answer running, else one waiting, else the asking turn while the answer has
// no turn yet, else the newest one if it failed or was stopped and no newer goal
// followed it.
func (conv *taskConversation) answeredGoal(sessionID string) (goal, answer int, ok bool) {
	for _, state := range []string{"running", "queued"} {
		for i := len(conv.Turns) - 1; i >= 0; i-- {
			if conv.Turns[i].State != state || !conv.takesAnswer(i) {
				continue
			}
			if goal, ok := conv.goalOf(i); ok {
				return goal, i, true
			}
		}
	}
	if goal, asker := conv.awaitedGoal(sessionID); goal >= 0 {
		return goal, asker, true
	}
	for i := len(conv.Turns) - 1; i >= 0; i-- {
		if conv.takesAnswer(i) {
			state := conv.Turns[i].State
			goal, ok = conv.goalOf(i)
			return goal, i, ok && (state == "failed" || state == "interrupted")
		}
		if conv.isGoalTurn(i) {
			break
		}
	}
	return 0, 0, false
}

// awaitedGoal returns the newest goal whose team request got a go-ahead that the
// service still holds for the session, and the turn that asked, or -1. Nothing
// is sent for a closed call, and a stopped goal's answer starts nothing.
func (conv *taskConversation) awaitedGoal(sessionID string) (goal, asker int) {
	goal, asker = -1, -1
	for _, call := range conv.Staffing {
		if !call.held() || call.OwnerSessionID != sessionID {
			continue
		}
		_, team := conv.answerTurns(call)
		i := conv.findTurn(call.OriginTurnID)
		if i < 0 || team.joined || team.stale || conv.goalStopped(i) {
			continue
		}
		if g, ok := conv.goalOf(i); ok && g > goal {
			goal, asker = g, i
		}
	}
	return goal, asker
}

// goalStopped reports a goal whose answers are turned down, by the service's own
// rule: the turn at asker, or one that got an answer after it, was stopped and
// not retried.
func (conv *taskConversation) goalStopped(asker int) bool {
	turns := []int{asker}
	for at := 0; at < len(turns); at++ {
		attempts := conv.attempts(turns[at])
		if state := conv.Turns[attempts[len(attempts)-1]].State; state == "interrupted" || state == "cancelled" {
			return true
		}
		for _, call := range conv.Staffing {
			if !slices.Contains(attempts, conv.findTurn(call.OriginTurnID)) {
				continue
			}
			answers, _ := conv.answerTurns(call)
			for _, i := range answers {
				if !slices.Contains(turns, i) {
					turns = append(turns, i)
				}
			}
		}
	}
	return false
}

// attempts returns the turn at i with the turns it retried and its own retries,
// oldest first.
func (conv *taskConversation) attempts(i int) []int {
	for {
		source := conv.findTurn(conv.Turns[i].RetryOfTurnID)
		if source < 0 {
			break
		}
		i = source
	}
	attempts := []int{i}
	for next := i + 1; next < len(conv.Turns); next++ {
		if conv.Turns[next].RetryOfTurnID == conv.Turns[i].ID {
			i = next
			attempts = append(attempts, i)
		}
	}
	return attempts
}

// goalOf follows the turn at i back through any answers to the turn that asked.
// A worker report's turn can ask too, and is no goal.
func (conv *taskConversation) goalOf(i int) (int, bool) {
	for conv.onlyAnswers(i) {
		asker := conv.askerOf(i)
		if asker < 0 {
			break
		}
		i = asker
	}
	return i, conv.isGoalTurn(i)
}

// standIn returns the goal a session's latest read takes instead of the turn at
// latest, for an answer not yet acted on or one that failed. A turn that
// runs comes first, and so does a newer one that waits to, unless the answer's
// turn waits for the user, which only its own goal shows.
func (conv *taskConversation) standIn(sessionID string, latest int) (int, bool) {
	goal, answer, ok := conv.answeredGoal(sessionID)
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

func (act taskActivity) pendingRequest() bool {
	if act.TurnID == "" && act.ActivityKind == "user_input" && domain.IsDecisionCardRequest(act.RequestID) {
		return false
	}
	return (act.ActivityKind == "approval" || act.ActivityKind == "user_input") && act.Status == "pending"
}

// waitsForUser reports a turn with an approval or question of its own still open.
func (conv *taskConversation) waitsForUser(turnID string) bool {
	return slices.ContainsFunc(conv.Activities, func(act taskActivity) bool {
		return act.TurnID == turnID && act.pendingRequest()
	})
}
