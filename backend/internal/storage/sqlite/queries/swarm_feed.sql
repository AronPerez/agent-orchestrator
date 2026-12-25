-- The feed of one swarm: what its sessions said to each other. Each query reads one
-- source, newest first, from after the entry named by after_at and after_id. The
-- literal before each id is the prefix the entry carries.

-- name: SelectSwarmGoalHolders :many
-- Every session that held the goal's turn or a retry of it.
WITH RECURSIVE goal(id) AS (
    SELECT CAST(sqlc.arg(turn_id) AS TEXT)
    UNION
    SELECT t.id FROM conversation_turns AS t JOIN goal ON t.retry_of_turn_id = goal.id
)
SELECT DISTINCT t.handled_by_session_id
FROM goal CROSS JOIN conversation_turns AS t ON t.id = goal.id
ORDER BY t.handled_by_session_id;

-- name: SelectSwarmFeedMessages :many
SELECT m.id, m.created_at, m.sender_session_id, t.handled_by_session_id,
    CAST(COALESCE(NULLIF(m.sender_display_name, ''), sender.display_name, '') AS TEXT) AS from_name,
    CAST(COALESCE(receiver.display_name, '') AS TEXT) AS to_name,
    CAST(substr(m.text, 1, 600) AS TEXT) AS body,
    CAST(length(m.text) > 600 AS INTEGER) AS truncated,
    CAST(m.client_message_id LIKE 'session-brief:%' AS INTEGER) AS is_brief,
    CAST(COALESCE(c.session_id, c.current_session_id, t.handled_by_session_id) AS TEXT) AS chat_session_id,
    m.sequence
FROM conversation_messages AS m
CROSS JOIN conversation_turns AS t ON t.id = m.turn_id
CROSS JOIN conversations AS c ON c.id = m.conversation_id
LEFT JOIN conversation_turns AS promoted ON promoted.id = t.promoted_to_turn_id
LEFT JOIN sessions AS sender ON sender.id = m.sender_session_id
LEFT JOIN sessions AS receiver ON receiver.id = t.handled_by_session_id
WHERE m.role = 'user'
  AND m.sender_session_id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(members) AS TEXT)) AS j)
  -- The literal term lets SQLite use the partial index on the sender.
  AND m.sender_session_id <> ''
  AND m.created_at >= sqlc.arg(since) AND (sqlc.narg(until) IS NULL OR m.created_at <= sqlc.narg(until))
  AND t.handled_by_session_id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(members) AS TEXT)) AS j)
  AND t.handled_by_review_id IS NULL AND t.rolled_back_at IS NULL AND t.state <> 'cancelled'
  AND promoted.rolled_back_at IS NULL
  AND c.project_id = sqlc.arg(project_id) AND c.review_id IS NULL
  AND (sqlc.arg(after_id) = '' OR m.created_at < sqlc.arg(after_at)
       OR m.created_at = sqlc.arg(after_at) AND 'message:' || m.id < sqlc.arg(after_id))
ORDER BY m.created_at DESC, m.id DESC
LIMIT sqlc.arg(row_limit);

-- name: SelectSwarmFeedSteers :many
-- A message put into a turn already running has no message row, only this activity.
SELECT a.id, a.created_at, t.handled_by_session_id,
    CAST(json_extract(NULLIF(a.detail_json, ''), '$.senderSessionId') AS TEXT) AS sender_session_id,
    CAST(COALESCE(NULLIF(json_extract(NULLIF(a.detail_json, ''), '$.senderDisplayName'), ''), sender.display_name, '') AS TEXT) AS from_name,
    CAST(COALESCE(receiver.display_name, '') AS TEXT) AS to_name,
    CAST(substr(COALESCE(json_extract(NULLIF(a.detail_json, ''), '$.text'), ''), 1, 600) AS TEXT) AS body,
    CAST(length(COALESCE(json_extract(NULLIF(a.detail_json, ''), '$.text'), '')) > 600 AS INTEGER) AS truncated,
    CAST(COALESCE(c.session_id, c.current_session_id, t.handled_by_session_id) AS TEXT) AS chat_session_id,
    a.sequence
FROM conversations AS c
CROSS JOIN conversation_activities AS a ON a.conversation_id = c.id AND a.kind = 'system'
CROSS JOIN conversation_turns AS t ON t.id = a.turn_id
LEFT JOIN sessions AS sender ON sender.id = json_extract(NULLIF(a.detail_json, ''), '$.senderSessionId')
LEFT JOIN sessions AS receiver ON receiver.id = t.handled_by_session_id
WHERE c.project_id = sqlc.arg(project_id) AND c.review_id IS NULL
  AND (c.scope = 'project'
       OR c.session_id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(members) AS TEXT)) AS j))
  AND json_extract(NULLIF(a.detail_json, ''), '$.event') = 'steer'
  -- A queued message sent as a steer is already listed as that message.
  AND json_extract(NULLIF(a.detail_json, ''), '$.sourceTurnId') IS NULL
  AND json_extract(NULLIF(a.detail_json, ''), '$.senderSessionId') IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(members) AS TEXT)) AS j)
  AND t.handled_by_session_id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(members) AS TEXT)) AS j)
  AND t.handled_by_review_id IS NULL AND t.rolled_back_at IS NULL
  AND a.created_at >= sqlc.arg(since) AND (sqlc.narg(until) IS NULL OR a.created_at <= sqlc.narg(until))
  AND (sqlc.arg(after_id) = '' OR a.created_at < sqlc.arg(after_at)
       OR a.created_at = sqlc.arg(after_at) AND 'steer:' || a.id < sqlc.arg(after_id))
ORDER BY a.created_at DESC, a.id DESC
LIMIT sqlc.arg(row_limit);

-- name: SelectSwarmFeedQuestions :many
-- A decision card ('ao-decision:') is a ledger call, which this feed leaves out.
SELECT a.id, a.created_at, t.handled_by_session_id,
    CAST(COALESCE(asker.display_name, '') AS TEXT) AS from_name,
    CAST(substr(a.summary, 1, 600) AS TEXT) AS body,
    CAST(length(a.summary) > 600 AS INTEGER) AS truncated,
    a.status,
    CAST(COALESCE(c.session_id, c.current_session_id, t.handled_by_session_id) AS TEXT) AS chat_session_id,
    a.sequence
FROM conversations AS c
CROSS JOIN conversation_activities AS a ON a.conversation_id = c.id AND a.kind IN ('approval', 'user_input')
CROSS JOIN conversation_turns AS t ON t.id = a.turn_id
LEFT JOIN sessions AS asker ON asker.id = t.handled_by_session_id
WHERE c.project_id = sqlc.arg(project_id) AND c.review_id IS NULL
  AND (c.scope = 'project'
       OR c.session_id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(speakers) AS TEXT)) AS j))
  AND t.handled_by_session_id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(speakers) AS TEXT)) AS j)
  AND a.request_id NOT GLOB 'ao-decision:*'
  AND t.handled_by_review_id IS NULL AND t.rolled_back_at IS NULL
  AND a.created_at >= sqlc.arg(since) AND (sqlc.narg(until) IS NULL OR a.created_at <= sqlc.narg(until))
  AND (sqlc.arg(after_id) = '' OR a.created_at < sqlc.arg(after_at)
       OR a.created_at = sqlc.arg(after_at) AND 'question:' || a.id < sqlc.arg(after_id))
ORDER BY a.created_at DESC, a.id DESC
LIMIT sqlc.arg(row_limit);

-- name: SelectSwarmFeedReports :many
-- Rows Orchestrator wrote itself ('silent', 'rpt_contract_') are not the session's words.
SELECT r.id, r.created_at, r.session_id, r.state,
    CAST(COALESCE(sender.display_name, '') AS TEXT) AS from_name,
    CAST(COALESCE(receiver.id, '') AS TEXT) AS receiver_session_id,
    CAST(COALESCE(receiver.display_name, '') AS TEXT) AS to_name,
    CAST(substr(CASE WHEN r.note <> '' THEN r.note ELSE r.message END, 1, 600) AS TEXT) AS body,
    CAST(length(CASE WHEN r.note <> '' THEN r.note ELSE r.message END) > 600 AS INTEGER) AS truncated
FROM reports AS r
LEFT JOIN conversation_turns AS delivered ON delivered.id = r.delivered_turn_id
LEFT JOIN sessions AS receiver
    ON receiver.id = COALESCE(NULLIF(r.target_session_id, ''), delivered.handled_by_session_id)
    AND receiver.project_id = r.project_id
LEFT JOIN sessions AS sender ON sender.id = r.session_id
WHERE r.session_id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(speakers) AS TEXT)) AS j)
  -- The unary plus keeps SQLite on the index by session.
  AND +r.project_id = sqlc.arg(project_id)
  AND r.state <> 'silent' AND r.id NOT GLOB 'rpt_contract_*'
  -- A reused session's reports to sessions outside the swarm are about other work.
  AND (r.session_id NOT IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(reused) AS TEXT)) AS j)
       OR receiver.id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(members) AS TEXT)) AS j))
  AND r.created_at >= sqlc.arg(since) AND (sqlc.narg(until) IS NULL OR r.created_at <= sqlc.narg(until))
  AND (sqlc.arg(after_id) = '' OR r.created_at < sqlc.arg(after_at)
       OR r.created_at = sqlc.arg(after_at) AND 'report:' || r.id < sqlc.arg(after_id))
ORDER BY r.created_at DESC, r.id DESC
LIMIT sqlc.arg(row_limit);
