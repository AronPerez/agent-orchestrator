-- name: ConversationProviderEventStored :one
SELECT EXISTS (
    SELECT 1 FROM conversation_provider_events
    WHERE conversation_id = ? AND provider_event_id = ? AND method = ?
);
