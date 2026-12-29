package chat

import (
	"context"
	"slices"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type promptedTurnStore interface {
	LastPromptedTurnHoldsQueue(context.Context, string) (bool, error)
}

// personsMessageQueued reports that a message of the person's is in the queue.
func personsMessageQueued(ctx context.Context, store Store, conversationID string) (bool, error) {
	queue, err := store.ListQueuedBatch(ctx, conversationID, 0)
	if errors.Is(err, domain.ErrNoQueuedTurn) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(queue, isPersons), nil
}

func isPersons(q domain.QueuedTurn) bool { return typedByUser(q) || resumesUser(q) }

// personsMessagesHeld reports that a message of the person's waits after a turn
// that did not complete, for them to send or delete. Call it with no turn
// running: only a completed one releases the queue. Messages AO sent itself do
// not count, since nobody may be there to send them.
func personsMessagesHeld(ctx context.Context, store Store, conversationID string) (bool, error) {
	if queued, err := personsMessageQueued(ctx, store, conversationID); err != nil || !queued {
		return false, err
	}
	if held, err := queueHeldByFailedTurn(ctx, store, conversationID); err != nil || held {
		return held, err
	}
	// A subagent's turn may have ended since.
	if turns, ok := store.(promptedTurnStore); ok {
		return turns.LastPromptedTurnHoldsQueue(ctx, conversationID)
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

// parksBehindPerson reports a message nobody typed that must not send the
// person's held messages. It is parked behind them, and goes when they do. A
// reviewer's chat takes its tasks as they come.
func (c *Controller) parksBehindPerson(ctx context.Context, msg ports.ChatUserMessage) (bool, error) {
	if c.reviewID != "" || !waitsForPerson(ctx, msg) || c.busy() {
		return false, nil
	}
	return personsMessagesHeld(ctx, c.store, c.conversation.ID)
}

// waitsForPerson reports a message that must not send what the person left
// waiting. A send with no named sender is a click in the app.
func waitsForPerson(ctx context.Context, msg ports.ChatUserMessage) bool {
	return !sentByUser(msg) && !ports.UnnamedSendFromContext(ctx)
}

func sentByUser(msg ports.ChatUserMessage) bool {
	return domain.UserSentMessage(normalizeOrigin(msg.Origin), msg.SenderSessionID, msg.AuthoredByUser)
}

// personsMessagesHeldAsleep is personsMessagesHeld for a session with no running
// agent, whose wake would send everything that waits.
func (s *Service) personsMessagesHeldAsleep(ctx context.Context, id domain.SessionID) (bool, error) {
	conversation, err := s.store.ConversationForSession(ctx, id)
	if errors.Is(err, domain.ErrNoConversation) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return personsMessagesHeld(ctx, s.store, conversation.ID)
}

// releaseParked starts a turn with what is parked, unless it waits with the
// person's held messages.
func (c *Controller) releaseParked(ctx context.Context) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if !c.busy() {
		if held, err := personsMessagesHeld(ctx, c.store, c.conversation.ID); err != nil || held {
			return err
		}
	}
	return c.drainLocked(ctx, true)
}

// cancelQueuedLocked deletes a queued message. When it was the last of the
// person's held ones, the automatic messages parked behind it start a turn:
// nobody is left to send them.
func (c *Controller) cancelQueuedLocked(ctx context.Context, turnID string) error {
	held := false
	if c.reviewID == "" && !c.busy() {
		var err error
		if held, err = personsMessagesHeld(ctx, c.store, c.conversation.ID); err != nil {
			return err
		}
	}
	if err := c.store.CancelQueuedTurnByID(ctx, c.conversation.ID, turnID, c.now()); err != nil || !held {
		return err
	}
	// The message is gone whatever happens next.
	ctx = context.WithoutCancel(ctx)
	held, err := personsMessagesHeld(ctx, c.store, c.conversation.ID)
	if err != nil {
		c.log.Error("chat: read what waits behind a deleted message", "session", c.sessionID, "error", err)
	} else if !held {
		_ = c.drainLocked(ctx, true) // drain logs failures.
	}
	return nil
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

type heldSinceStore interface {
	MessagesHeldSince(context.Context, string, time.Time) ([]domain.QueuedTurn, error)
}

// MessagesHeldSince reports that a turn ended after since without completing while
// a message of the person's was queued, whether or not it still is.
func (s *Service) MessagesHeldSince(ctx context.Context, id domain.SessionID, since time.Time) (bool, error) {
	turns, ok := s.store.(heldSinceStore)
	if !ok {
		return false, nil
	}
	conversation, err := s.store.ConversationForSession(ctx, id)
	if errors.Is(err, domain.ErrNoConversation) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	held, err := turns.MessagesHeldSince(ctx, conversation.ID, since)
	return slices.ContainsFunc(held, isPersons), err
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
