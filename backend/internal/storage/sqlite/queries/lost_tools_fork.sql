-- Commands, file changes and other tools an agent process that is gone was at
-- outside any turn: nothing else ends them. A tool can be stored as reasoning,
-- a subagent's launch for one; it has detail, and the agent's thoughts have none.
-- name: FailLostTurnlessTools :exec
UPDATE conversation_activities
SET status = 'failed', revision = revision + 1, updated_at = sqlc.arg(updated_at)
WHERE conversation_id = sqlc.arg(conversation_id)
  AND turn_id IS NULL
  AND status = 'running'
  AND (kind IN ('command', 'file_change', 'mcp_tool') OR (kind = 'reasoning' AND detail_json <> ''));
