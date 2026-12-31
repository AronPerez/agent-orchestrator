-- Commands, file changes and other tools an agent process that is gone was at
-- outside any turn: nothing else ends them. A tool can be stored as reasoning,
-- a subagent's launch for one; it has detail, and the agent's thoughts have none.
-- name: FailLostTurnlessTools :exec
UPDATE conversation_activities
SET status = 'failed', revision = revision + 1, updated_at = sqlc.arg(updated_at)
WHERE conversation_activities.conversation_id = sqlc.arg(conversation_id)
  AND conversation_activities.status = 'running'
  AND (
    (conversation_activities.turn_id IS NULL AND (
        conversation_activities.kind IN ('command', 'file_change', 'mcp_tool')
        OR (conversation_activities.kind = 'reasoning' AND conversation_activities.detail_json <> '')
    ))
    OR (conversation_activities.kind = 'command' AND conversation_activities.provider_item_id <> '' AND (
        SELECT approval.status = 'resolved'
            AND approval.sequence > conversation_activities.sequence
            AND approval.created_at >= owner.completed_at
            AND json_extract(approval.detail_json, '$.decision') <> ''
            AND conversation_activities.updated_at >= approval.created_at
            AND NOT EXISTS (
                SELECT 1 FROM conversation_turns AS later
                WHERE later.conversation_id = approval.conversation_id
                  AND later.id <> owner.id AND later.started_at >= approval.created_at
            )
            AND EXISTS (
                SELECT 1 FROM json_each(approval.detail_json, '$.decisions') AS choice
                WHERE choice.type = 'object'
                  AND json_extract(choice.value, '$.id') = json_extract(approval.detail_json, '$.decision')
                  AND json_extract(choice.value, '$.kind') IN ('allow_once', 'allow_always')
            )
        FROM conversation_activities AS approval
        JOIN conversation_turns AS owner ON owner.id = conversation_activities.turn_id
        WHERE approval.conversation_id = conversation_activities.conversation_id
          AND approval.branch_id = conversation_activities.branch_id
          AND approval.kind = 'approval' AND approval.turn_id IS NULL
          AND json_valid(approval.detail_json)
          AND json_extract(approval.detail_json, '$.toolItemId') = conversation_activities.provider_item_id
        ORDER BY approval.sequence DESC LIMIT 1
    ))
  );
