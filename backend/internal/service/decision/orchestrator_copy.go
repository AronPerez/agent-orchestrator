package decision

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// chatDeliveryIDPrefix starts the client message ID a Chat keeps for a decision
// answer it was sent (session_manager.DeliverDecisionAnswer).
const chatDeliveryIDPrefix = "decision:"

// orchestratorCopy is what the project's chat says of an answer that was sent to
// the orchestrator and not recorded as delivered.
type orchestratorCopy struct {
	// session is the orchestrator the copy went to. Empty means there is no copy
	// the asking session has to wait for.
	session domain.SessionID
	// arrived is false while nobody knows yet whether the orchestrator has it.
	arrived bool
}

// readOrchestratorCopy reads the stored receipt, so the answer is the same after a
// service restart. A terminal orchestrator keeps no receipt.
func (d *Deliverer) readOrchestratorCopy(ctx context.Context, owner domain.SessionRecord, call domain.DecisionCall) (orchestratorCopy, error) {
	// The project's orchestrators share one chat.
	conversation, err := d.store.ProjectConversation(ctx, owner.ProjectID)
	if errors.Is(err, domain.ErrNoConversation) {
		return orchestratorCopy{}, nil
	}
	if err != nil {
		return orchestratorCopy{}, err
	}
	message, found, err := d.store.ConversationMessageByClientID(ctx, conversation.ID, chatDeliveryIDPrefix+call.StandingEntryID)
	if err != nil || !found {
		return orchestratorCopy{}, err
	}
	turn, err := d.store.TurnByID(ctx, message.TurnID)
	// A message sent with another one is judged by the turn that carried it.
	if err == nil && turn.DeliveredWithTurnID != "" {
		turn, err = d.store.TurnByID(ctx, turn.DeliveredWithTurnID)
	}
	// A copy that never went out is judged by the retry that brought it.
	for err == nil && turn.State == domain.TurnStateFailed && turn.ProviderDeliveryState == domain.ProviderDeliveryNone {
		retry, found, readErr := d.store.RetryTurnIDForSource(ctx, conversation.ID, turn.ID)
		if readErr != nil || !found {
			err = readErr
			break
		}
		turn, err = d.store.TurnByID(ctx, retry)
	}
	if err != nil {
		return orchestratorCopy{}, err
	}
	// The asking session may be an orchestrator: its own receipt is not a copy.
	if turn.HandledBySessionID == owner.ID {
		return orchestratorCopy{}, nil
	}
	// Only this mark shows the agent has it.
	if turn.ProviderDeliveryState == domain.ProviderDeliveryAccepted {
		return orchestratorCopy{session: turn.HandledBySessionID, arrived: true}, nil
	}
	// Otherwise wait only for a copy that can still produce output by itself. A
	// turn that ended without any does not count, even one set to resume after a
	// usage limit, and neither does the turn of an archived orchestrator.
	if turn.State != domain.TurnStateQueued && turn.State != domain.TurnStateRunning {
		return orchestratorCopy{}, nil
	}
	orchestrator, found, err := d.store.GetSession(ctx, turn.HandledBySessionID)
	if err != nil || !found || orchestrator.IsTerminated {
		return orchestratorCopy{}, err
	}
	// A crash leaves the turn reading running until the orchestrator is resumed.
	if orchestrator.Activity.State == domain.ActivityExited && d.orchestratorGone(ctx, orchestrator, call) {
		return orchestratorCopy{}, nil
	}
	return orchestratorCopy{session: turn.HandledBySessionID}, nil
}

// orchestratorGone reports that nothing live can take an exited orchestrator's
// turn. "exited" alone can be stale, so it asks the send path: that refuses a
// gone session before reaching the chat (session_manager.DeliverDecisionAnswer),
// and a chat that already holds the message does not send it again.
func (d *Deliverer) orchestratorGone(ctx context.Context, orchestrator domain.SessionRecord, call domain.DecisionCall) bool {
	// A terminal session would take the send as new input.
	if domain.NormalizeSessionMode(orchestrator.Mode) != domain.SessionModeChat {
		return true
	}
	err := d.messenger.DeliverAsPerson(ctx, orchestrator.ID, DeliveryMessage(call, OwnerEnded), call.StandingEntryID, d.now().UTC())
	return errors.Is(err, ErrSessionEnded)
}

// settleOrchestratorCopy records the orchestrator as the receiver once its copy
// arrived, and keeps the delivery pending until then. It reports the same as
// deliver.
func (d *Deliverer) settleOrchestratorCopy(ctx context.Context, call domain.DecisionCall, held orchestratorCopy) (bool, bool) {
	// The grant is held in memory, so a service restart drops it.
	if d.fallback != nil {
		d.fallback.AuthorizeFallbackOutcome(call.ID, call.StandingEntryID, held.session)
	}
	if !held.arrived {
		if wait := d.waitFor(call); !wait.orchestratorLogged {
			wait.orchestratorLogged = true
			d.log.Warn("decision answer waits for the orchestrator's copy", "call", call.ID, "session", held.session)
		}
		return true, false
	}
	orchestrator, found, err := d.store.GetSession(ctx, held.session)
	if err != nil || !found {
		d.logFailure(call.ID, "load the orchestrator that got the answer", err)
		return true, false
	}
	recorded := d.record(ctx, call, domain.DecisionDeliveredPayload{
		ForEntry: call.StandingEntryID, Status: domain.DecisionDeliveredSent,
		SessionID: orchestrator.ID, SessionName: sessionName(orchestrator), Fallback: true,
	})
	if recorded && d.fallback != nil {
		d.fallback.RevokeFallbackOutcome(call.ID, call.StandingEntryID, orchestrator.ID)
	}
	return !recorded, true
}
