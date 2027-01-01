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

-- The turns that carried a prompt and ended, since a time, with anything but
-- completion. Not limited to the active branch: each ended while it was.
-- name: ListPromptedTurnsNotCompletedSince :many
SELECT conversation_turns.* FROM conversation_turns
WHERE conversation_turns.conversation_id = sqlc.arg(conversation_id)
  AND conversation_turns.promoted_to_turn_id IS NULL
  AND conversation_turns.state NOT IN ('queued', 'running', 'cancelled', 'completed')
  AND conversation_turns.completed_at >= sqlc.arg(since)
  AND EXISTS (SELECT 1 FROM conversation_messages AS prompt
              WHERE prompt.turn_id = conversation_turns.id AND prompt.role = 'user');

-- The messages that were in the queue at a time, whatever became of them since,
-- except those a Stop took out: it leaves them interrupted before they started.
-- One sent with others started when the turn it was sent in did.
-- name: ListMessagesQueuedAt :many
SELECT queued.id, message.text, message.origin, message.sender_session_id, message.authored_by_user
FROM conversation_turns AS queued
JOIN conversation_messages AS message ON message.turn_id = queued.id AND message.role = 'user'
JOIN conversation_turns AS sent ON sent.id = COALESCE(queued.promoted_to_turn_id, queued.id)
WHERE queued.conversation_id = sqlc.arg(conversation_id)
  AND queued.requested_at <= sqlc.arg(at)
  AND NOT (sent.state = 'interrupted' AND sent.started_at IS NULL)
  AND ((sent.started_at IS NULL AND sent.completed_at IS NULL)
       OR COALESCE(sent.started_at, sent.completed_at) > sqlc.arg(at));

-- Defer a claimed batch that waits with the person's held messages, and mark it as
-- such. The mark is part of the batch id, so reports filed later do not join it.
-- name: HoldReportBatch :execrows
UPDATE reports
SET delivery_state = 'pending', available_at = max(available_at, sqlc.arg(available_at)),
    claim_token = '', claimed_at = NULL, last_error = sqlc.arg(last_error),
    delivery_batch_id = CASE WHEN instr(delivery_batch_id, CAST(sqlc.arg(mark) AS TEXT)) > 0
        THEN delivery_batch_id ELSE delivery_batch_id || CAST(sqlc.arg(mark) AS TEXT) END
WHERE project_id = sqlc.arg(project_id) AND delivery_state = 'claimed'
  AND claim_token = sqlc.arg(claim_token);

-- Put back the reports of a queued message that a stop cancelled, as
-- RequeueReportsOfUndeliveredTurn does. A stop ends the session's subagents too,
-- so their results stay behind unless with_subagents.
-- name: RequeueReportsOfStoppedTurn :many
UPDATE reports
SET delivery_state = 'pending', claim_token = '', claimed_at = NULL, acknowledged_at = NULL,
    delivered_turn_id = '', maybe_sent = 0,
    available_at = CASE WHEN filter_reason = 'held: stopped' THEN created_at ELSE available_at END,
    delivery_batch_id = delivery_batch_id || ':again:' || delivered_turn_id
WHERE delivery_state IN ('pending', 'claimed', 'acknowledged') AND delivered_turn_id = sqlc.arg(turn_id)
  AND (CAST(sqlc.arg(with_subagents) AS BOOLEAN)
       OR session_id NOT IN (SELECT id FROM sessions WHERE kind = 'subagent'))
RETURNING *;

-- Keep put-back reports from being due after a person's Stop. One that reached
-- this chat because its own target had ended now belongs to this chat's lane.
-- name: HoldStoppedReports :exec
UPDATE reports
SET filter_decision = 'ride_along',
    filter_reason = CASE WHEN filter_reason = sqlc.arg(user_started_reason) THEN filter_reason ELSE sqlc.arg(stopped_reason) END,
    available_at = sqlc.arg(available_at),
    target_session_id = CASE WHEN target_session_id = sqlc.arg(session_id) THEN target_session_id ELSE '' END,
    delivery_batch_id = sqlc.arg(delivery_batch_id)
WHERE delivery_state = 'pending' AND id IN (sqlc.slice(ids));

-- Let the stopped reports for a session be due, or keep them from it again. A
-- report for the project's orchestrator names no target.
-- name: RescheduleStoppedReports :execrows
UPDATE reports
SET available_at = sqlc.arg(available_at)
WHERE delivery_state = 'pending' AND filter_reason = sqlc.arg(stopped_reason)
  AND (target_session_id = sqlc.arg(target_session_id)
       OR (target_session_id = '' AND project_id = (
           SELECT sessions.project_id FROM sessions
           WHERE sessions.id = sqlc.arg(target_session_id) AND sessions.kind = 'orchestrator')));

-- One whose wake was submitted keeps its batch (domain.ReportBatchSentMark).
-- name: AssignStoppedReportsToBatch :exec
UPDATE reports
SET delivery_batch_id = sqlc.arg(delivery_batch_id)
WHERE project_id = sqlc.arg(project_id) AND target_session_id = sqlc.arg(target_session_id)
  AND delivery_state = 'pending' AND instr(delivery_batch_id, CAST(sqlc.arg(stopped_prefix) AS TEXT)) = 1
  AND instr(delivery_batch_id, CAST(sqlc.arg(sent_mark) AS TEXT)) = 0;

-- name: MarkStoppedReportBatchSent :exec
UPDATE reports
SET delivery_batch_id = delivery_batch_id || CAST(sqlc.arg(sent_mark) AS TEXT)
WHERE project_id = sqlc.arg(project_id) AND delivery_state = 'claimed' AND claim_token = sqlc.arg(claim_token)
  AND instr(delivery_batch_id, CAST(sqlc.arg(stopped_prefix) AS TEXT)) = 1
  AND instr(delivery_batch_id, CAST(sqlc.arg(sent_mark) AS TEXT)) = 0;

-- name: TurnCarriesSubagentReports :one
SELECT EXISTS (
    SELECT 1 FROM reports
    WHERE delivery_state IN ('pending', 'claimed', 'acknowledged') AND delivered_turn_id = sqlc.arg(turn_id)
      AND session_id IN (SELECT id FROM sessions WHERE kind = 'subagent')
);

-- A message that a stop, a delete or a close took out of the queue: the agent
-- never got it.
-- name: SelectWithdrawnTurn :one
SELECT handled_by_session_id, state FROM conversation_turns
WHERE id = sqlc.arg(id)
  AND (state IN ('cancelled', 'interrupted') OR (state = 'failed' AND error_message = sqlc.arg(never_delivered)))
  AND provider_delivery_state = 'none' AND provider_turn_id = '' AND started_at IS NULL
  AND promoted_to_turn_id IS NULL;

-- name: FirstUnbatchedPendingReport :one
SELECT id FROM reports
WHERE project_id = sqlc.arg(project_id) AND target_session_id = sqlc.arg(target_session_id)
  AND delivery_state = 'pending' AND delivery_batch_id = ''
ORDER BY available_at, created_at, id
LIMIT 1;

-- Messages that were taken from the queue, alone or with others, before the send
-- of the first was tried: dispatch records the attempt before it sends anything.
-- A stopped or killed service keeps that record. After a power cut the last one
-- can be missing, as the database runs with synchronous(NORMAL).
-- name: ListUntriedTurns :many
SELECT turn.id FROM conversation_turns AS turn
WHERE turn.handled_by_session_id = sqlc.arg(session_id) AND turn.handled_by_review_id IS NULL
  AND turn.provider_delivery_state = 'none' AND turn.provider_turn_id = '' AND turn.rolled_back_at IS NULL
  AND (turn.state = 'running'
       OR (turn.state = 'queued' AND turn.promotion_started_at IS NOT NULL AND EXISTS (
           SELECT 1 FROM conversation_turns AS first
           WHERE first.conversation_id = turn.conversation_id AND first.handled_by_session_id = turn.handled_by_session_id
             AND first.state = 'running' AND first.provider_delivery_state = 'none' AND first.provider_turn_id = ''
             AND first.rolled_back_at IS NULL)));

-- A message that was closed before its send was tried has nothing left on it that
-- looks like a send, as if it had only waited. See ListNeverSentMessages.
-- name: ClearSendOfUntriedTurns :exec
UPDATE conversation_turns
SET promotion_started_at = NULL, provider_input_text = ''
WHERE id IN (sqlc.slice(ids)) AND state = 'failed';

-- Failed messages without any trace of a send.
-- name: ListNeverSentMessages :many
SELECT turn.id AS turn_id, turn.requested_at, message.text, message.origin, message.sender_session_id, message.authored_by_user
FROM conversation_turns AS turn
JOIN conversation_messages AS message ON message.turn_id = turn.id AND message.role = 'user'
WHERE turn.id IN (sqlc.slice(turn_ids)) AND turn.state = 'failed'
  AND turn.provider_delivery_state = 'none' AND turn.provider_turn_id = '' AND turn.provider_input_text = ''
  AND turn.started_at IS NULL AND turn.promotion_started_at IS NULL AND turn.promoted_to_turn_id IS NULL;

-- A retry or an edit repeats another message's reports without owning them. The
-- results of subagents that a stop ended stay with the message it took back.
-- name: ListTurnsThatGaveReportsBack :many
SELECT turn.id FROM conversation_turns AS turn
WHERE turn.id IN (sqlc.slice(turn_ids)) AND turn.state IN ('failed', 'interrupted') AND turn.provider_turn_id = ''
  AND turn.retry_of_turn_id IS NULL
  AND NOT EXISTS (SELECT 1 FROM conversation_branches WHERE replacement_turn_id = turn.id)
  AND NOT EXISTS (SELECT 1 FROM reports WHERE delivered_turn_id = turn.id AND delivery_state <> 'pending'
      AND NOT (turn.state = 'interrupted' AND turn.started_at IS NULL AND turn.provider_delivery_state = 'none'
          AND session_id IN (SELECT id FROM sessions WHERE kind = 'subagent')));

-- A move took this message out of the queue with its reports in the text. They
-- stay claimed, still naming it, so that nothing sends them while it is away and
-- a restart keeps them while the move is underway, for at most an hour.
-- name: HoldReportsOfMovedTurn :exec
UPDATE reports
SET delivery_state = 'claimed', acknowledged_at = NULL, maybe_sent = 0,
    claim_token = 'moved:' || (SELECT turn.handled_by_session_id FROM conversation_turns AS turn WHERE turn.id = sqlc.arg(turn_id)),
    claimed_at = sqlc.arg(claimed_at),
    available_at = CASE WHEN filter_reason = 'held: stopped' THEN created_at ELSE available_at END,
    delivery_batch_id = delivery_batch_id || ':again:' || delivered_turn_id
WHERE delivery_state IN ('pending', 'claimed', 'acknowledged') AND delivered_turn_id = sqlc.arg(turn_id);

-- The message will not come back to a session that ended.
-- name: ReleaseReportsOfEndedMove :execrows
UPDATE reports
SET delivery_state = 'pending', claim_token = '', claimed_at = NULL
WHERE delivery_state = 'claimed' AND claim_token = 'moved:' || (
    SELECT ended.id FROM sessions AS ended WHERE ended.id = sqlc.arg(session_id) AND ended.is_terminated = 1);

-- name: ListReportsLeftWithTurn :many
SELECT * FROM reports WHERE delivered_turn_id = sqlc.arg(turn_id) AND delivery_state <> 'pending';
