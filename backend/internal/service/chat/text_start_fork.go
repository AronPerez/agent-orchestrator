package chat

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// textStartStore is implemented by stores that can tell what they already hold of a
// text the driver may know only the last part of.
type textStartStore interface {
	MessageTextEndingIn(ctx context.Context, conversationID, providerItemID, text string) (string, error)
	ActivityTextEndingIn(ctx context.Context, conversationID, providerItemID, text string) (string, error)
	ProviderEventStored(ctx context.Context, conversationID, providerEventID, method string) (bool, error)
}

// settledText is the text to end event's item with: the driver's, or the stored one
// when the driver may lack its start and the stored one has it.
func (c *Controller) settledText(ctx context.Context, event ports.ChatEvent) (string, error) {
	stored, ok := c.store.(textStartStore)
	if !ok || !event.TextMayLackStart {
		return event.Text, nil
	}
	if event.Kind == ports.ChatEventMessageCompleted {
		return stored.MessageTextEndingIn(ctx, c.conversation.ID, event.ProviderItemID, event.Text)
	}
	return stored.ActivityTextEndingIn(ctx, c.conversation.ID, event.ProviderItemID, event.Text)
}

// unlessStoredEarlier skips project for a replayed piece of text that is stored under
// its earlier identity. The kind is compared too: a start event can have that identity.
func (c *Controller) unlessStoredEarlier(event ports.ChatEvent, project func(context.Context) error) func(context.Context) error {
	store, ok := c.store.(textStartStore)
	if !ok || event.EarlierEventID == "" {
		return project
	}
	return func(ctx context.Context) error {
		stored, err := store.ProviderEventStored(ctx, c.conversation.ID, event.EarlierEventID, string(event.Kind))
		if err != nil || stored {
			return err
		}
		return project(ctx)
	}
}
