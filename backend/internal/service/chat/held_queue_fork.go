package chat

import (
	"context"
	"slices"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type promptedTurnStore interface {
	LastPromptedTurnFailed(context.Context, string) (bool, error)
}

// personsMessagesHeld reports that a message of the person's waits after a failed
// turn, for them to send or delete. Call it with no turn running: only a
// completed one releases the queue. Messages AO sent itself do not count, since
// nobody may be there to send them.
func personsMessagesHeld(ctx context.Context, store Store, conversationID string) (bool, error) {
	queue, err := store.ListQueuedBatch(ctx, conversationID, 0)
	if errors.Is(err, domain.ErrNoQueuedTurn) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !slices.ContainsFunc(queue, func(q domain.QueuedTurn) bool { return typedByUser(q) || resumesUser(q) }) {
		return false, nil
	}
	if held, err := queueHeldByFailedTurn(ctx, store, conversationID); err != nil || held {
		return held, err
	}
	// A subagent's turn may have ended since.
	if turns, ok := store.(promptedTurnStore); ok {
		return turns.LastPromptedTurnFailed(ctx, conversationID)
	}
	return false, nil
}

func heldRefusal(ctx context.Context, store Store, conversationID string) error {
	held, err := personsMessagesHeld(ctx, store, conversationID)
	if err == nil && held {
		err = ports.ErrMessagesHeld
	}
	return err
}

// refuseIfHeld refuses a relay that must not send the person's held messages. A
// stored usage-limit hold keeps the queue by itself, so the relay joins it.
func (c *Controller) refuseIfHeld(ctx context.Context, msg ports.ChatUserMessage) error {
	if !msg.KeepsHeldMessages || c.busy() {
		return nil
	}
	if held, err := c.queueHeld(ctx); err != nil || held {
		return err
	}
	return heldRefusal(ctx, c.store, c.conversation.ID)
}

// MessagesHeld reports that a relay marked by ports.WithHeldMessagesKept would be
// refused now, unless inChat: the chat has the message with clientMessageID already.
func (s *Service) MessagesHeld(ctx context.Context, id domain.SessionID, clientMessageID string) (held, inChat bool, err error) {
	record, err := s.requireChatSession(ctx, id)
	if err != nil {
		return false, false, err
	}
	msg := ports.ChatUserMessage{KeepsHeldMessages: true}
	controller, controllerErr := s.Controller(id)
	if record.HibernatedAt != nil || controllerErr != nil {
		err = s.refuseIfHeldAsleep(ctx, id, msg)
	} else if !controller.busy() {
		// A turn's end is saved and acted on under this lock.
		controller.sendMu.Lock()
		err = controller.refuseIfHeld(ctx, msg)
		controller.sendMu.Unlock()
	}
	if !errors.Is(err, ports.ErrMessagesHeld) {
		return false, false, err
	}
	conversation, err := s.store.ConversationForSession(ctx, id)
	if err != nil {
		return false, false, err
	}
	return true, messageAlreadyRecorded(ctx, s.store, conversation.ID, clientMessageID), nil
}

// refuseIfHeldAsleep is refuseIfHeld for a session with no running agent, whose
// wake would send everything that waits.
func (s *Service) refuseIfHeldAsleep(ctx context.Context, id domain.SessionID, msg ports.ChatUserMessage) error {
	if !msg.KeepsHeldMessages {
		return nil
	}
	conversation, err := s.store.ConversationForSession(ctx, id)
	if errors.Is(err, domain.ErrNoConversation) {
		return nil
	}
	if err != nil {
		return err
	}
	if msg.ClientMessageID != "" && messageAlreadyRecorded(ctx, s.store, conversation.ID, msg.ClientMessageID) {
		return nil
	}
	return heldRefusal(ctx, s.store, conversation.ID)
}
