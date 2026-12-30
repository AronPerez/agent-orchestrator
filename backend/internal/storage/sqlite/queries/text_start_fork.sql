-- name: ConversationProviderEventStored :one
-- The last condition always holds. Without it SQLite cannot use the index, which leaves
-- out events without an id, and reads every event of the conversation.
SELECT EXISTS (
    SELECT 1 FROM conversation_provider_events
    WHERE conversation_id = ? AND provider_event_id = ? AND method = ? AND provider_event_id <> ''
);
