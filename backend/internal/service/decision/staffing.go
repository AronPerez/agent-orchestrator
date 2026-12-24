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

// goalStopped reports that the turn that raised a team request, or a turn that
// got an earlier answer to it, was cancelled or interrupted and not retried.
func (d *Deliverer) goalStopped(ctx context.Context, project domain.ProjectID, call domain.DecisionCall) (bool, error) {
	// The project's orchestrators share one chat.
	conversation, err := d.store.ProjectConversation(ctx, project)
	if errors.Is(err, domain.ErrNoConversation) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	entries, err := d.store.ListDecisionEntries(ctx, call.ID)
	if err != nil {
		return false, err
	}
	turns := []string{call.Raised.OriginTurnID}
	for _, entry := range sentEntryIDs(entries) {
		message, found, err := d.store.ConversationMessageByClientID(ctx, conversation.ID, chatDeliveryIDPrefix+entry)
		if err != nil {
			return false, err
		}
		if found {
			turns = append(turns, message.TurnID)
		}
	}
	for _, turnID := range turns {
		state, err := d.lastTurnState(ctx, conversation.ID, turnID)
		if err != nil {
			return false, err
		}
		if state == domain.TurnStateCancelled || state == domain.TurnStateInterrupted {
			return true, nil
		}
	}
	return false, nil
}

// lastTurnState follows a turn to the one that carried it and to its retries. A
// turn that no longer exists has no state.
func (d *Deliverer) lastTurnState(ctx context.Context, conversationID, turnID string) (domain.TurnState, error) {
	for {
		turn, err := d.store.TurnByID(ctx, turnID)
		if errors.Is(err, domain.ErrNoConversationTurn) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		if turn.DeliveredWithTurnID != "" {
			turnID = turn.DeliveredWithTurnID
			continue
		}
		retry, found, err := d.store.RetryTurnIDForSource(ctx, conversationID, turnID)
		if err != nil || !found {
			return turn.State, err
		}
		turnID = retry
	}
}
