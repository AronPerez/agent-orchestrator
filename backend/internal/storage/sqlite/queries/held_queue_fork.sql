-- The last turn on the active branch lineage to end that carried a prompt. A
-- subagent's turn has none, and may end after the turn that started it failed.
-- name: SelectLastEndedPromptedTurnState :one
WITH RECURSIVE active_path(branch_id, max_sequence) AS (
    SELECT conversations.active_branch_id, CAST(NULL AS INTEGER)
    FROM conversations
    WHERE conversations.id = sqlc.arg(conversation_id)
    UNION ALL
    SELECT branch.parent_branch_id,
           CASE
               WHEN path.max_sequence IS NULL THEN branch.fork_after_sequence
               WHEN branch.fork_after_sequence < path.max_sequence THEN branch.fork_after_sequence
               ELSE path.max_sequence
           END
    FROM active_path AS path
    JOIN conversation_branches AS branch ON branch.id = path.branch_id
    WHERE branch.parent_branch_id IS NOT NULL
)
SELECT conversation_turns.state FROM conversation_turns
JOIN active_path AS path ON path.branch_id = conversation_turns.branch_id
JOIN conversation_messages AS prompt ON prompt.turn_id = conversation_turns.id AND prompt.role = 'user'
WHERE conversation_turns.conversation_id = sqlc.arg(conversation_id)
  AND conversation_turns.promoted_to_turn_id IS NULL
  AND conversation_turns.rolled_back_at IS NULL
  AND conversation_turns.state NOT IN ('queued', 'running', 'cancelled')
  AND (path.max_sequence IS NULL OR prompt.sequence <= path.max_sequence)
ORDER BY conversation_turns.completed_at DESC, conversation_turns.rowid DESC
LIMIT 1;
