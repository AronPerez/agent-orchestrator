package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A team request is the call an orchestrator raises before it starts workers
// another session asked for. Its goal waits for the answer: the ledger is read
// each time, so nothing about the wait is stored with the goal.

const answerDeliveryPrefix = "decision:"

const (
	taskPhaseAwaitingApproval = "awaiting_approval"
	taskPhaseAnswerPending    = "answer_pending"
)

// maxTaskCallLookup is the most calls one id lookup takes.
const maxTaskCallLookup = 100

type taskStaffingCall struct {
	ID                      string   `json:"id"`
	State                   string   `json:"state"`
	Choice                  string   `json:"choice"`
	Option                  int      `json:"option"`
	StandingEntryID         string   `json:"standingEntryId"`
	Delivery                string   `json:"delivery"`
	OwnerSessionID          string   `json:"ownerSessionId"`
	OriginTurnID            string   `json:"originTurnId"`
	Retired                 bool     `json:"retired"`
	DeliveredAnswerEntryIDs []string `json:"deliveredAnswerEntryIds"`
}

// taskTeamCall is one of a goal's team requests. joined and stale say what
// became of the current answer in the conversation.
type taskTeamCall struct {
	taskStaffingCall
	joined, stale bool
}

// taskTeam is what a goal's team requests leave it waiting for.
type taskTeam struct {
	open, pending, declined bool
	// gone names an ended orchestrator whose request can no longer be answered or delivered.
	gone string
}

func (call taskStaffingCall) answeredBy(entry string) bool {
	return entry == call.StandingEntryID || slices.Contains(call.DeliveredAnswerEntryIDs, entry)
}

// declined reports "do not start" (the second option) or a dismissal.
func (call taskStaffingCall) declined() bool {
	return call.Choice == "" || call.Choice == domain.DecisionChoiceOption && call.Option == 2
}

func answerEntry(msg taskMessage) (string, bool) {
	entry, ok := strings.CutPrefix(msg.ClientMessageID, answerDeliveryPrefix)
	return entry, ok && msg.Role == "user"
}

func linkedCallID(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if id, ok := strings.CutPrefix(strings.TrimSpace(line), domain.DecisionCallURL("")); ok {
			return id
		}
	}
	return ""
}

// isTeamAnswer reports a message that carries the answer to a team request,
// stale or not: it continues a goal and is never a new one.
func (conv *taskConversation) isTeamAnswer(msg taskMessage) bool {
	entry, ok := answerEntry(msg)
	if !ok {
		return false
	}
	linked := linkedCallID(msg.Text)
	return slices.ContainsFunc(conv.Staffing, func(call taskStaffingCall) bool {
		return call.ID == linked || call.answeredBy(entry)
	})
}

// isAnswer reports a message that answers a team request or a late question of
// a turn: it continues that goal and is never a new one.
func (conv *taskConversation) isAnswer(msg taskMessage) bool {
	asked, _ := conv.askedIn(msg)
	return asked != "" || conv.isTeamAnswer(msg)
}

func (conv *taskConversation) onlyAnswers(turnID string) bool {
	found := false
	for _, msg := range conv.Messages {
		if msg.TurnID == turnID && msg.Role == "user" {
			if !conv.isAnswer(msg) {
				return false
			}
			found = true
		}
	}
	return found
}

// answerTurns returns the turns that carried an answer of call to the
// orchestrator. A stale answer starts nothing, so its turn is left out.
func (conv *taskConversation) answerTurns(call taskStaffingCall) (turns []int, team taskTeamCall) {
	team.taskStaffingCall = call
	for _, msg := range conv.Messages {
		entry, ok := answerEntry(msg)
		if !ok || !call.answeredBy(entry) {
			continue
		}
		i := conv.findTurn(msg.TurnID)
		if i < 0 {
			continue
		}
		current := entry == call.StandingEntryID
		if strings.Contains(msg.Text, domain.StaleDecisionAnswerPrefix) {
			team.stale = team.stale || current
			continue
		}
		team.joined = team.joined || current
		turns = append(turns, i)
	}
	return turns, team
}

func readTeam(calls []taskTeamCall, sess taskSession) taskTeam {
	var team taskTeam
	declined, continued := false, false
	for _, call := range calls {
		gone := call.OwnerSessionID != sess.ID || sess.IsTerminated
		switch {
		case call.State == string(domain.DecisionStateWithdrawn):
		case call.State == string(domain.DecisionStateNeedsYou):
			if call.Retired {
				continue
			}
			if gone {
				team.gone = call.OwnerSessionID
			} else {
				team.open = true
			}
		case call.declined():
			declined = true
		default:
			continued = true
			switch {
			case call.joined:
			case gone:
				team.gone = call.OwnerSessionID
			case !call.stale && call.Delivery != string(domain.DecisionDeliveryNoSession) && call.Delivery != string(domain.DecisionDeliveryOutdated):
				team.pending = true
			}
		}
	}
	team.declined = declined && !continued && !team.open && team.gone == ""
	return team
}

// readStaffing loads the team requests behind the loaded turns and answers.
func (c *commandContext) readStaffing(ctx context.Context, conv *taskConversation) error {
	var callIDs []string
	turnIDs := make([]string, 0, len(conv.Turns)+len(conv.BatchedDeliveries))
	for _, turn := range conv.Turns {
		turnIDs = append(turnIDs, turn.ID)
	}
	for _, batched := range conv.BatchedDeliveries {
		turnIDs = append(turnIDs, batched.TurnID)
	}
	for _, msg := range conv.Messages {
		if _, ok := answerEntry(msg); !ok {
			continue
		}
		if id := linkedCallID(msg.Text); id != "" && !slices.Contains(callIDs, id) {
			callIDs = append(callIDs, id)
		}
	}
	callIDs = callIDs[max(0, len(callIDs)-maxTaskCallLookup):]
	calls, err := c.staffingCalls(ctx, turnIDs, callIDs)
	conv.Staffing = calls
	return err
}

func (c *commandContext) staffingCalls(ctx context.Context, turnIDs, callIDs []string) ([]taskStaffingCall, error) {
	if c.ledger != nil {
		found, err := c.ledger(ctx, turnIDs, callIDs)
		if err != nil {
			return nil, fmt.Errorf("read decisions: %w", err)
		}
		calls := make([]taskStaffingCall, len(found))
		for i, staffing := range found {
			call := staffing.Call
			calls[i] = taskStaffingCall{
				ID: call.ID, State: string(call.State), Choice: call.Choice, Option: call.Option,
				StandingEntryID: call.StandingEntryID, Delivery: string(call.Delivery),
				OwnerSessionID: string(call.Raised.OwnerSessionID), OriginTurnID: call.Raised.OriginTurnID,
				Retired: call.Retired, DeliveredAnswerEntryIDs: staffing.DeliveredEntryIDs,
			}
		}
		return calls, nil
	}
	var calls []taskStaffingCall
	for _, query := range []struct {
		key string
		ids []string
	}{{"originTurnId", turnIDs}, {"ids", callIDs}} {
		if len(query.ids) == 0 {
			continue
		}
		var got struct {
			Calls []taskStaffingCall `json:"calls"`
		}
		err := c.getJSON(ctx, "decisions?"+url.Values{query.key: {strings.Join(query.ids, ",")}}.Encode(), &got)
		var apiErr apiResponseError
		if errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusNotFound || apiErr.StatusCode == http.StatusNotImplemented) {
			return nil, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read decisions: %w", err)
		}
		for _, call := range got.Calls {
			// An older service ignores the filter and lists other calls.
			if call.OriginTurnID == "" || query.key == "originTurnId" && !slices.Contains(query.ids, call.OriginTurnID) {
				continue
			}
			if !slices.ContainsFunc(calls, func(seen taskStaffingCall) bool { return seen.ID == call.ID }) {
				calls = append(calls, call)
			}
		}
	}
	return calls, nil
}
