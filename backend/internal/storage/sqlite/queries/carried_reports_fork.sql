-- The messages in the chat that reports of a lane wait again although they were
-- saved with them: the service quit, or the send failed, before the reports were
-- saved as delivered. Only two kinds are listed: one that the agent answered or
-- wrote something for, and one that waits in the queue untouched, as in
-- ListNeverDeliveredTurns. Of anything in between nobody knows whether the agent
-- got it, so its reports are sent again: twice is better than never. A message
-- that a turn took along has the answer, and the end, of that turn.
-- name: ListMessagesCarryingPendingReports :many
SELECT t.id AS turn_id, t.handled_by_session_id, m.client_message_id, m.created_at
FROM conversation_turns t
JOIN conversation_turns lead ON lead.id = COALESCE(t.promoted_to_turn_id, t.id)
JOIN conversation_messages m ON m.turn_id = t.id AND m.role = 'user'
WHERE t.id IN (
    SELECT r.delivered_turn_id FROM reports r
    WHERE r.project_id = sqlc.arg(project_id) AND r.target_session_id = sqlc.arg(target_session_id)
      AND r.delivery_state = 'pending' AND r.delivered_turn_id <> ''
  )
  AND t.state <> 'cancelled' AND t.rolled_back_at IS NULL
  AND ((lead.provider_delivery_state = 'accepted' AND lead.state <> 'failed')
       OR (t.state = 'queued' AND t.promotion_started_at IS NULL AND t.provider_delivery_state = 'none'
           AND t.provider_turn_id = '' AND t.started_at IS NULL))
ORDER BY m.created_at, m.sequence;

-- name: ListPendingReportsCarriedByTurn :many
SELECT * FROM reports
WHERE project_id = sqlc.arg(project_id) AND target_session_id = sqlc.arg(target_session_id)
  AND delivery_state = 'pending' AND delivered_turn_id = sqlc.arg(turn_id);

-- name: AcknowledgeReportsCarriedByTurn :many
UPDATE reports
SET delivery_state = 'acknowledged', acknowledged_at = sqlc.arg(acknowledged_at),
    claim_token = delivered_turn_id, claimed_at = sqlc.arg(acknowledged_at)
WHERE project_id = sqlc.arg(project_id) AND target_session_id = sqlc.arg(target_session_id)
  AND delivery_state = 'pending' AND delivered_turn_id = sqlc.arg(turn_id)
RETURNING id;

-- The follow-ups marked as told in a turn, without the watches that a report
-- fired. One that is still due was not marked completely, and is listed as due.
-- name: ListFollowUpsToldInTurn :many
SELECT * FROM orchestrator_follow_ups
WHERE fired_turn_id = sqlc.arg(turn_id) AND fired_report_id = ''
  AND (status <> 'open' OR due_at > sqlc.arg(saved_at))
ORDER BY created_at, id;
