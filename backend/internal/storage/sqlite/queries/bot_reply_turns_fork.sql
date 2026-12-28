-- name: LinkBotReplyToTurn :exec
INSERT INTO bot_reply_turns (origin_session_id, client_message_id, target_project_id, turn_id)
VALUES (?, ?, ?, ?)
ON CONFLICT (origin_session_id, client_message_id, target_project_id) DO UPDATE SET turn_id = excluded.turn_id;

-- name: MoveBotRepliesToTurn :exec
UPDATE bot_reply_turns SET turn_id = sqlc.arg(to_turn_id) WHERE turn_id = sqlc.arg(from_turn_id);

-- name: OweBotRepliesOfTurn :exec
UPDATE bot_mentions SET reply_shared = 0
WHERE (origin_session_id, client_message_id, target_project_id) IN (
    SELECT origin_session_id, client_message_id, target_project_id FROM bot_reply_turns WHERE turn_id = ?
);

-- name: UnlinkBotRepliesOfTurn :exec
DELETE FROM bot_reply_turns WHERE turn_id = ?;

-- A stop settles a message that still waited as interrupted, like one that ran,
-- but only one that ran has a start. One closed with its chat says so in its error.
-- name: QueuedTurnDropped :one
SELECT EXISTS (
    SELECT 1 FROM conversation_turns
    WHERE id = sqlc.arg(id) AND (state = 'cancelled'
        OR (state = 'failed' AND error_message = sqlc.arg(never_delivered))
        OR (state = 'interrupted' AND started_at IS NULL AND provider_turn_id = ''))
);
