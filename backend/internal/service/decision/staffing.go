package decision

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// StaffingCalls returns the team requests raised from any of turnIDs, and those among callIDs.
func (s *Service) StaffingCalls(ctx context.Context, turnIDs, callIDs []string) ([]domain.StaffingCall, error) {
	var calls []domain.DecisionCall
	if len(turnIDs) > 0 {
		found, err := s.store.ListDecisionCallsByOriginTurn(ctx, turnIDs)
		if err != nil {
			return nil, err
		}
		calls = found
	}
	if len(callIDs) > 0 {
		found, err := s.Lookup(ctx, callIDs)
		if err != nil {
			return nil, err
		}
		calls = append(calls, found...)
	}
	out := make([]domain.StaffingCall, 0, len(calls))
	for _, call := range calls {
		if call.Raised.OriginTurnID == "" || slices.ContainsFunc(out, func(seen domain.StaffingCall) bool { return seen.Call.ID == call.ID }) {
			continue
		}
		delivered, err := s.deliveredEntryIDs(ctx, call.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, domain.StaffingCall{Call: call, DeliveredEntryIDs: delivered})
	}
	return out, nil
}

func (s *Service) deliveredEntryIDs(ctx context.Context, callID string) ([]string, error) {
	entries, err := s.store.ListDecisionEntries(ctx, callID)
	if err != nil {
		return nil, err
	}
	return sentEntryIDs(entries), nil
}

// sentEntryIDs lists the answer entries that reached a session.
func sentEntryIDs(entries []domain.DecisionEntry) []string {
	var delivered []string
	for _, entry := range entries {
		var payload domain.DecisionDeliveredPayload
		if entry.Kind != domain.DecisionKindDelivered || json.Unmarshal(entry.Payload, &payload) != nil {
			continue
		}
		if payload.Status == domain.DecisionDeliveredSent && !slices.Contains(delivered, payload.ForEntry) {
			delivered = append(delivered, payload.ForEntry)
		}
	}
	return delivered
}

// isStaffingAnswer reports a standing answer to a team request.
func isStaffingAnswer(call domain.DecisionCall) bool {
	return call.StandingKind == domain.DecisionKindAnswered && call.Raised.OriginTurnID != "" && domain.IsGoalStaffingCall(call.Raised)
}

// goalStopped reports that a turn of the goal was cancelled or interrupted and
// not retried. The goal's turns are followed forward from the one that raised
// this request: requests raised there, the turns that got their answers, and so
// on.
func (d *Deliverer) goalStopped(ctx context.Context, project domain.ProjectID, call domain.DecisionCall) (bool, error) {
	// The project's orchestrators share one chat.
	conversation, err := d.store.ProjectConversation(ctx, project)
	if errors.Is(err, domain.ErrNoConversation) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	first, err := d.firstAttempt(ctx, call.Raised.OriginTurnID)
	if err != nil {
		return false, err
	}
	turns := []string{first}
	for i := 0; i < len(turns); i++ {
		attempts, state, err := d.followTurn(ctx, conversation.ID, turns[i])
		if err != nil {
			return false, err
		}
		if state == domain.TurnStateCancelled || state == domain.TurnStateInterrupted {
			return true, nil
		}
		requests, err := d.store.ListDecisionCallsByOriginTurn(ctx, attempts)
		if err != nil {
			return false, err
		}
		for _, request := range requests {
			answered, err := d.answeredTurns(ctx, conversation.ID, request.ID)
			if err != nil {
				return false, err
			}
			for _, turnID := range answered {
				if !slices.Contains(turns, turnID) {
					turns = append(turns, turnID)
				}
			}
		}
	}
	return false, nil
}

// answeredTurns returns the turns that got an answer to the call.
func (d *Deliverer) answeredTurns(ctx context.Context, conversationID, callID string) ([]string, error) {
	entries, err := d.store.ListDecisionEntries(ctx, callID)
	if err != nil {
		return nil, err
	}
	var turns []string
	for _, entry := range sentEntryIDs(entries) {
		message, found, err := d.store.ConversationMessageByClientID(ctx, conversationID, chatDeliveryIDPrefix+entry)
		if err != nil {
			return nil, err
		}
		if found {
			turns = append(turns, message.TurnID)
		}
	}
	return turns, nil
}

// unstoppedTurn returns turnID, or "" when that turn, or the one that carried its
// message, was cancelled or interrupted. An orchestrator that its own background
// job wakes after a Stop is no longer working for the stopped goal, whose team
// requests goalStopped would turn down.
func (s *Service) unstoppedTurn(ctx context.Context, turnID string) (string, error) {
	for id := turnID; id != ""; {
		turn, err := s.store.TurnByID(ctx, id)
		if errors.Is(err, domain.ErrNoConversationTurn) {
			return turnID, nil
		}
		if err != nil {
			return "", err
		}
		if turn.State == domain.TurnStateCancelled || turn.State == domain.TurnStateInterrupted {
			return "", nil
		}
		id = turn.DeliveredWithTurnID
	}
	return turnID, nil
}

// firstAttempt returns the turn that a retried turn started from.
func (d *Deliverer) firstAttempt(ctx context.Context, turnID string) (string, error) {
	for {
		turn, err := d.store.TurnByID(ctx, turnID)
		if errors.Is(err, domain.ErrNoConversationTurn) {
			return turnID, nil
		}
		if err != nil || turn.RetryOfTurnID == "" {
			return turnID, err
		}
		turnID = turn.RetryOfTurnID
	}
}

// followTurn follows a turn to the one that carried it and to its retries, and
// returns those turns with the last one's state. A turn that no longer exists has
// no state.
func (d *Deliverer) followTurn(ctx context.Context, conversationID, turnID string) ([]string, domain.TurnState, error) {
	turns := []string{turnID}
	for {
		turn, err := d.store.TurnByID(ctx, turnID)
		if errors.Is(err, domain.ErrNoConversationTurn) {
			return turns, "", nil
		}
		if err != nil {
			return nil, "", err
		}
		next := turn.DeliveredWithTurnID
		if next == "" {
			retry, found, err := d.store.RetryTurnIDForSource(ctx, conversationID, turnID)
			if err != nil || !found {
				return turns, turn.State, err
			}
			next = retry
		}
		turnID = next
		turns = append(turns, turnID)
	}
}
