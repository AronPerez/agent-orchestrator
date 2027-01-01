package store

import (
	"context"
	"database/sql"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// MessageTextEndingIn returns the stored text of a message if it ends in text, which
// may be only its last part, and text itself otherwise.
func (s *Store) MessageTextEndingIn(ctx context.Context, conversationID, providerItemID, text string) (string, error) {
	message, err := s.conversationReader(ctx).SelectConversationMessageByProviderItem(ctx,
		gen.SelectConversationMessageByProviderItemParams{ConversationID: conversationID, ProviderItemID: providerItemID})
	return textEndingIn(message.Text, text, err)
}

// ActivityTextEndingIn is MessageTextEndingIn for the text an activity streamed.
func (s *Store) ActivityTextEndingIn(ctx context.Context, conversationID, providerItemID, text string) (string, error) {
	activity, err := s.conversationReader(ctx).SelectConversationActivityByProviderItem(ctx,
		gen.SelectConversationActivityByProviderItemParams{ConversationID: conversationID, ProviderItemID: providerItemID})
	return textEndingIn(activity.StreamedText, text, err)
}

func textEndingIn(stored, text string, err error) (string, error) {
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", errors.Errorf("read the stored text: %w", err)
	}
	if strings.HasSuffix(stored, text) {
		return stored, nil
	}
	return text, nil
}

// ProviderEventStored reports whether an event of this kind is archived under
// providerEventID.
func (s *Store) ProviderEventStored(ctx context.Context, conversationID, providerEventID, method string) (bool, error) {
	stored, err := s.conversationReader(ctx).ConversationProviderEventStored(ctx, gen.ConversationProviderEventStoredParams{
		ConversationID: conversationID, ProviderEventID: providerEventID, Method: method,
	})
	if err != nil {
		return false, errors.Errorf("look up provider event %s: %w", providerEventID, err)
	}
	return stored, nil
}
