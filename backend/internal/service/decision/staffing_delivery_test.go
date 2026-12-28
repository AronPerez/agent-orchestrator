package decision

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

const (
	teamChat = "project-chat"
	teamTurn = "turn-7"

	staleStoppedLine = domain.StaleDecisionAnswerPrefix + "the goal was stopped. Start no workers for it. The requester has to ask again."
	staleEndedLine   = domain.StaleDecisionAnswerPrefix + "the orchestrator that asked has ended or been replaced. Start no workers for it. The requester has to ask again."
)

type teamDelivery struct{ *operationDelivery }

// newTeamDelivery gives the orchestrator a chat holding the turn that raises the
// team requests.
func newTeamDelivery(t *testing.T) teamDelivery {
	d := teamDelivery{newOperationDelivery(t)}
	ctx, store := context.Background(), d.fixture.store
	record, ok, err := store.GetSession(ctx, d.fixture.orch)
	if err != nil || !ok {
		t.Fatalf("GetSession(%s) = %v, %v", d.fixture.orch, ok, err)
	}
	terminateDecisionSession(t, d.fixture, record.ID)
	record.ID, record.Mode = "", domain.SessionModeChat
	created, err := store.CreateSession(ctx, record)
	if err != nil {
		t.Fatal(err)
	}
	d.fixture.orch = created.ID
	orch := created.ID
	if _, err := store.CreateConversation(ctx, teamChat, domain.ConversationScopeProject, "shop", orch, d.clock); err != nil {
		t.Fatalf("create project chat: %v", err)
	}
	if err := store.ClaimChatControllerGeneration(ctx, orch, "gen-1"); err != nil {
		t.Fatalf("claim chat controller: %v", err)
	}
	d.addTurn(teamTurn, "goal")
	d.settleTurn(teamTurn, domain.TurnStateCompleted)
	return d
}

func (d teamDelivery) addTurn(turnID, clientID string) {
	d.t.Helper()
	if _, err := d.fixture.store.AppendUserMessage(context.Background(), teamChat, d.fixture.orch, "gen-1", domain.ConversationMessage{
		ID: "msg-" + turnID, Text: "words", Origin: domain.MessageOriginAutomation, ClientMessageID: clientID,
	}, turnID, d.clock); err != nil {
		d.t.Fatalf("add turn %s: %v", turnID, err)
	}
}

func (d teamDelivery) settleTurn(turnID string, state domain.TurnState) {
	d.t.Helper()
	if err := d.fixture.store.SettleTurnByID(context.Background(), turnID, state, "", d.clock); err != nil {
		d.t.Fatalf("settle turn %s: %v", turnID, err)
	}
}

func (d teamDelivery) retry(source, turnID string) {
	d.t.Helper()
	if _, err := d.fixture.store.AppendRetryUserMessage(context.Background(), teamChat, d.fixture.orch, "gen-1", domain.ConversationMessage{
		ID: "msg-" + turnID, Text: "words", Origin: domain.MessageOriginHuman, ClientMessageID: turnID,
	}, turnID, source, d.clock); err != nil {
		d.t.Fatalf("retry turn %s: %v", source, err)
	}
}

func (d teamDelivery) raise() domain.DecisionCall {
	d.t.Helper()
	call, err := d.fixture.service.Raise(context.Background(), Actor{Session: d.fixture.orch}, teamRequestInput())
	if err != nil {
		d.t.Fatal(err)
	}
	return call
}

func (d teamDelivery) answer(callID string, option int) domain.DecisionCall {
	d.t.Helper()
	answered, err := d.fixture.service.Answer(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, callID, AnswerInput{
		Choice: domain.DecisionChoiceOption, Option: option,
	})
	if err != nil {
		d.t.Fatal(err)
	}
	return answered
}

// raiseFrom raises another team request from the turn.
func (d teamDelivery) raiseFrom(turnID, title string) domain.DecisionCall {
	d.t.Helper()
	input := teamRequestInput()
	input.OriginTurnID, input.Title = turnID, title
	call, err := d.fixture.service.Raise(context.Background(), Actor{Session: d.fixture.orch}, input)
	if err != nil {
		d.t.Fatal(err)
	}
	return call
}

// carry answers a request, delivers it and settles the turn that got it.
func (d teamDelivery) carry(callID, turnID string, state domain.TurnState) {
	d.t.Helper()
	answered := d.answer(callID, 1)
	d.pass(0, d.fixture.orch, nil, 0)
	d.addTurn(turnID, "decision:"+answered.StandingEntryID)
	d.settleTurn(turnID, state)
}

// wantMessage checks the last message sent and that the delivery is settled.
func (d teamDelivery) wantMessage(callID string, to domain.SessionID, staleLine string) {
	d.t.Helper()
	if len(d.messenger.messages) == 0 {
		d.t.Fatal("no message was sent")
	}
	sent := d.messenger.messages[len(d.messenger.messages)-1]
	if sent.session != to || !strings.Contains(sent.text, "ao decision outcome "+callID) {
		d.t.Fatalf("message = %+v, want one for %s with the outcome command", sent, to)
	}
	if staleLine == "" {
		if strings.Contains(sent.text, domain.StaleDecisionAnswerPrefix) || !strings.Contains(sent.text, bindingLine) {
			d.t.Fatalf("message = %q, want the answer to carry out", sent.text)
		}
	} else if !strings.Contains(sent.text, "\n"+staleLine+"\n") || strings.Contains(sent.text, bindingLine) || strings.Contains(sent.text, "Carry this out") {
		d.t.Fatalf("message = %q, want %q instead of the answer to carry out", sent.text, staleLine)
	}
	if stored := getDecisionCall(d.t, d.fixture, callID); stored.Delivery != domain.DecisionDeliverySent {
		d.t.Fatalf("delivery = %q, want sent", stored.Delivery)
	}
}

func TestDelivererMarksATeamAnswerForAStoppedGoal(t *testing.T) {
	for name, tc := range map[string]struct {
		turns func(teamDelivery)
		stale string
	}{
		"completed goal":   {turns: func(teamDelivery) {}},
		"interrupted goal": {turns: func(d teamDelivery) { d.settleTurn(teamTurn, domain.TurnStateInterrupted) }, stale: staleStoppedLine},
		"cancelled goal":   {turns: func(d teamDelivery) { d.settleTurn(teamTurn, domain.TurnStateCancelled) }, stale: staleStoppedLine},
		"interrupted and retried": {turns: func(d teamDelivery) {
			d.settleTurn(teamTurn, domain.TurnStateInterrupted)
			d.retry(teamTurn, "turn-8")
		}},
		"retry stopped": {turns: func(d teamDelivery) {
			d.settleTurn(teamTurn, domain.TurnStateInterrupted)
			d.retry(teamTurn, "turn-8")
			d.settleTurn("turn-8", domain.TurnStateCancelled)
		}, stale: staleStoppedLine},
	} {
		t.Run(name, func(t *testing.T) {
			d := newTeamDelivery(t)
			call := d.answer(d.raise().ID, 1)
			tc.turns(d)
			d.pass(24*time.Hour, d.fixture.orch, nil, 0)
			d.wantMessage(call.ID, d.fixture.orch, tc.stale)
		})
	}
}

// takenAlong reads teamTurn's message as taken along by another turn.
type takenAlong struct {
	Store
	by domain.ConversationTurn
}

func (s takenAlong) TurnByID(ctx context.Context, turnID string) (domain.ConversationTurn, error) {
	if turnID == s.by.ID {
		return s.by, nil
	}
	turn, err := s.Store.TurnByID(ctx, turnID)
	turn.DeliveredWithTurnID = s.by.ID
	return turn, err
}

// An orchestrator that its own background job woke asks for a team after its last turn ended.
func TestATeamRequestMadeAfterAStopIsNotPartOfTheStoppedGoal(t *testing.T) {
	for name, tc := range map[string]struct {
		before func(teamDelivery)
		origin string
	}{
		"the last turn completed":       {before: func(teamDelivery) {}, origin: teamTurn},
		"the last turn was interrupted": {before: func(d teamDelivery) { d.settleTurn(teamTurn, domain.TurnStateInterrupted) }},
		"the last turn was cancelled":   {before: func(d teamDelivery) { d.settleTurn(teamTurn, domain.TurnStateCancelled) }},
		"it was taken along by a completed turn": {before: func(d teamDelivery) {
			d.fixture.service.store = takenAlong{d.fixture.store, domain.ConversationTurn{ID: "turn-8", State: domain.TurnStateCompleted}}
		}, origin: teamTurn},
		"it was taken along by a stopped turn": {before: func(d teamDelivery) {
			d.fixture.service.store = takenAlong{d.fixture.store, domain.ConversationTurn{ID: "turn-8", State: domain.TurnStateInterrupted}}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			d := newTeamDelivery(t)
			tc.before(d)
			call := d.raise()
			if got := call.Raised.OriginTurnID; got != tc.origin {
				t.Fatalf("origin turn = %q, want %q", got, tc.origin)
			}
			d.answer(call.ID, 1)
			d.pass(0, d.fixture.orch, nil, 0)
			d.wantMessage(call.ID, d.fixture.orch, "")
		})
	}
}

func TestDelivererMarksATeamAnswerWhenTheGoalStoppedOnAnotherRequest(t *testing.T) {
	for name, tc := range map[string]struct {
		goal  func(teamDelivery) domain.DecisionCall // returns the request answered last
		stale string
	}{
		"the other answer's turn completed": {goal: func(d teamDelivery) domain.DecisionCall {
			other, late := d.raiseFrom(teamTurn, "Team A?"), d.raiseFrom(teamTurn, "Team B?")
			d.carry(other.ID, "answer-1", domain.TurnStateCompleted)
			return late
		}},
		"the other answer's turn stopped": {goal: func(d teamDelivery) domain.DecisionCall {
			other, late := d.raiseFrom(teamTurn, "Team A?"), d.raiseFrom(teamTurn, "Team B?")
			d.carry(other.ID, "answer-1", domain.TurnStateInterrupted)
			return late
		}, stale: staleStoppedLine},
		"a request raised by that turn had its turn stopped": {goal: func(d teamDelivery) domain.DecisionCall {
			other, late := d.raiseFrom(teamTurn, "Team A?"), d.raiseFrom(teamTurn, "Team B?")
			d.carry(other.ID, "answer-1", domain.TurnStateCompleted)
			d.carry(d.raiseFrom("answer-1", "Team C?").ID, "answer-2", domain.TurnStateCancelled)
			return late
		}, stale: staleStoppedLine},
		"raised by a retry of the goal turn": {goal: func(d teamDelivery) domain.DecisionCall {
			other := d.raiseFrom(teamTurn, "Team A?")
			d.settleTurn(teamTurn, domain.TurnStateInterrupted)
			d.retry(teamTurn, "turn-8")
			late := d.raiseFrom("turn-8", "Team B?")
			d.carry(other.ID, "answer-1", domain.TurnStateInterrupted)
			return late
		}, stale: staleStoppedLine},
	} {
		t.Run(name, func(t *testing.T) {
			d := newTeamDelivery(t)
			call := d.answer(tc.goal(d).ID, 1)
			d.pass(0, d.fixture.orch, nil, 0)
			d.wantMessage(call.ID, d.fixture.orch, tc.stale)
		})
	}
}

func TestDelivererSendsAChangedTeamAnswerAsFresh(t *testing.T) {
	for name, tc := range map[string]struct {
		state domain.TurnState
		stale string
	}{
		"declined goal":       {state: domain.TurnStateCompleted},
		"stopped answer turn": {state: domain.TurnStateInterrupted, stale: staleStoppedLine},
	} {
		t.Run(name, func(t *testing.T) {
			d := newTeamDelivery(t)
			call := d.answer(d.raise().ID, 2)
			d.pass(0, d.fixture.orch, nil, 0)
			d.addTurn("answer-turn", "decision:"+call.StandingEntryID)
			d.settleTurn("answer-turn", tc.state)

			d.answer(call.ID, 1)
			d.pass(0, d.fixture.orch, nil, 0)
			d.wantMessage(call.ID, d.fixture.orch, tc.stale)
			if len(d.messenger.messages) != 2 {
				t.Fatalf("messages = %+v, want the changed answer sent again", d.messenger.messages)
			}
		})
	}
}

func TestDelivererTellsTheNextOrchestratorATeamAnswerIsStale(t *testing.T) {
	d := newTeamDelivery(t)
	call := d.answer(d.raise().ID, 1)
	old := d.fixture.orch
	record, ok, err := d.fixture.store.GetSession(context.Background(), old)
	if err != nil || !ok {
		t.Fatalf("GetSession(%s) = %v, %v", old, ok, err)
	}
	terminateDecisionSession(t, d.fixture, old)
	record.ID = ""
	next, err := d.fixture.store.CreateSession(context.Background(), record)
	if err != nil {
		t.Fatal(err)
	}

	d.pass(0, old, nil, 0)
	d.wantMessage(call.ID, next.ID, staleEndedLine)
}

func TestDelivererKeepsATeamAnswerForItsBusyOrStoppedOrchestrator(t *testing.T) {
	for name, refusal := range map[string]error{"busy": ErrSessionBusy, "stopped": ErrSessionEnded} {
		t.Run(name, func(t *testing.T) {
			d := newTeamDelivery(t)
			call := d.answer(d.raise().ID, 1)
			for range 2 {
				d.pass(operationLimit, d.fixture.orch, refusal, 1)
			}
			d.wantSentTo()
			d.wantLimitLogs(0)

			d.pass(0, d.fixture.orch, nil, 0)
			d.wantMessage(call.ID, d.fixture.orch, "")
		})
	}
}

// An earlier attempt that was not confirmed may have used the other words.
func TestDelivererRetriesATeamAnswerWithTheWordsAlreadySent(t *testing.T) {
	for name, tc := range map[string]struct {
		state domain.TurnState
		sent  string
	}{
		"goal stopped since": {state: domain.TurnStateInterrupted},
		"goal resumed since": {state: domain.TurnStateCompleted, sent: staleStoppedLine},
	} {
		t.Run(name, func(t *testing.T) {
			d := newTeamDelivery(t)
			call := d.answer(d.raise().ID, 1)
			d.settleTurn(teamTurn, tc.state)
			d.pass(0, d.fixture.orch, fmt.Errorf("first words: %w", domain.ErrClientMessageConflict), 0)
			d.wantMessage(call.ID, d.fixture.orch, tc.sent)
		})
	}
}
