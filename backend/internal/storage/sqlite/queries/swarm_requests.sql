-- name: InsertSwarmRequest :exec
INSERT OR IGNORE INTO swarm_requests (
    id, project_id, client_message_id, recipient_session_id, sent_to_session_id, asked_by_session_id, asked_by_name,
    started_in_session_id, started_in_name, started_from, goal, turn_id, requested_at, asked_by_agent
)
SELECT
    CAST(sqlc.arg(id) AS TEXT), recipient.project_id, CAST(sqlc.arg(client_message_id) AS TEXT), recipient.id, recipient.id,
    CAST(sqlc.arg(asked_by_session_id) AS TEXT),
    CAST(COALESCE(NULLIF(CAST(sqlc.arg(asked_by_name) AS TEXT), ''), asker.display_name, '') AS TEXT),
    CAST(COALESCE(started.id, '') AS TEXT), CAST(COALESCE(started.display_name, '') AS TEXT),
    CAST(sqlc.arg(started_from) AS TEXT),
    CAST(sqlc.arg(goal) AS TEXT), CAST(sqlc.arg(turn_id) AS TEXT), sqlc.arg(requested_at), sqlc.arg(asked_by_agent)
FROM sessions AS recipient
LEFT JOIN sessions AS asker ON asker.id = CAST(sqlc.arg(asked_by_session_id) AS TEXT)
LEFT JOIN sessions AS started
    ON started.id = CAST(sqlc.arg(started_in_session_id) AS TEXT) AND started.project_id = recipient.project_id
WHERE recipient.id = sqlc.arg(recipient_session_id);

-- name: ListSwarmRequests :many
SELECT r.* FROM swarm_requests AS r
WHERE (sqlc.narg(id) IS NULL OR r.id = sqlc.narg(id))
  AND (sqlc.narg(project_id) IS NULL OR r.project_id = sqlc.narg(project_id))
  AND (sqlc.narg(session_id) IS NULL
       OR r.recipient_session_id = sqlc.narg(session_id)
       OR r.sent_to_session_id = sqlc.narg(session_id)
       OR r.started_in_session_id = sqlc.narg(session_id)
       OR r.asked_by_session_id = sqlc.narg(session_id))
  AND (sqlc.narg(client_message_id) IS NULL OR r.client_message_id = sqlc.narg(client_message_id))
  AND (sqlc.narg(state) IS NULL OR r.state = sqlc.narg(state)
       OR sqlc.narg(state) = 'active' AND (r.state = 'open' OR EXISTS (
           SELECT 1 FROM json_each(r.workers_json) AS w WHERE json_extract(w.value, '$.state') = 'working')))
  AND (sqlc.narg(worker_session_id) IS NULL OR EXISTS (
       SELECT 1 FROM json_each(r.workers_json) AS w
       WHERE json_extract(w.value, '$.sessionId') = sqlc.narg(worker_session_id)
         AND json_extract(w.value, '$.reused') IS NULL))
  -- instr, not LIKE: % and _ in the text are plain characters.
  AND (sqlc.narg(query) IS NULL
       OR instr(lower(r.goal), lower(sqlc.narg(query))) > 0
       OR instr(lower(r.result), lower(sqlc.narg(query))) > 0
       OR EXISTS (SELECT 1 FROM projects AS p WHERE p.id = r.project_id
           AND instr(lower(COALESCE(NULLIF(p.display_name, ''), p.id)), lower(sqlc.narg(query))) > 0)
       OR EXISTS (SELECT 1 FROM json_each(r.workers_json) AS w
           WHERE instr(lower(json_extract(w.value, '$.name')), lower(sqlc.narg(query))) > 0
              OR EXISTS (SELECT 1 FROM json_each(w.value, '$.files') AS f WHERE instr(lower(f.value), lower(sqlc.narg(query))) > 0)
              OR EXISTS (SELECT 1 FROM json_each(w.value, '$.pullRequests') AS pr
                  WHERE instr(lower(json_extract(pr.value, '$.title')), lower(sqlc.narg(query))) > 0)))
  AND (sqlc.narg(after_at) IS NULL OR r.requested_at < sqlc.narg(after_at)
       OR r.requested_at = sqlc.narg(after_at) AND r.id > sqlc.narg(after_id))
ORDER BY r.requested_at DESC, r.id
LIMIT sqlc.arg(row_limit);

-- name: CountSwarmRequests :one
-- The same filters as ListSwarmRequests, whatever the page.
SELECT COUNT(*) FROM swarm_requests AS r
WHERE (sqlc.narg(id) IS NULL OR r.id = sqlc.narg(id))
  AND (sqlc.narg(project_id) IS NULL OR r.project_id = sqlc.narg(project_id))
  AND (sqlc.narg(session_id) IS NULL
       OR r.recipient_session_id = sqlc.narg(session_id)
       OR r.sent_to_session_id = sqlc.narg(session_id)
       OR r.started_in_session_id = sqlc.narg(session_id)
       OR r.asked_by_session_id = sqlc.narg(session_id))
  AND (sqlc.narg(client_message_id) IS NULL OR r.client_message_id = sqlc.narg(client_message_id))
  AND (sqlc.narg(state) IS NULL OR r.state = sqlc.narg(state)
       OR sqlc.narg(state) = 'active' AND (r.state = 'open' OR EXISTS (
           SELECT 1 FROM json_each(r.workers_json) AS w WHERE json_extract(w.value, '$.state') = 'working')))
  AND (sqlc.narg(worker_session_id) IS NULL OR EXISTS (
       SELECT 1 FROM json_each(r.workers_json) AS w
       WHERE json_extract(w.value, '$.sessionId') = sqlc.narg(worker_session_id)
         AND json_extract(w.value, '$.reused') IS NULL))
  -- instr, not LIKE: % and _ in the text are plain characters.
  AND (sqlc.narg(query) IS NULL
       OR instr(lower(r.goal), lower(sqlc.narg(query))) > 0
       OR instr(lower(r.result), lower(sqlc.narg(query))) > 0
       OR EXISTS (SELECT 1 FROM projects AS p WHERE p.id = r.project_id
           AND instr(lower(COALESCE(NULLIF(p.display_name, ''), p.id)), lower(sqlc.narg(query))) > 0)
       OR EXISTS (SELECT 1 FROM json_each(r.workers_json) AS w
           WHERE instr(lower(json_extract(w.value, '$.name')), lower(sqlc.narg(query))) > 0
              OR EXISTS (SELECT 1 FROM json_each(w.value, '$.files') AS f WHERE instr(lower(f.value), lower(sqlc.narg(query))) > 0)
              OR EXISTS (SELECT 1 FROM json_each(w.value, '$.pullRequests') AS pr
                  WHERE instr(lower(json_extract(pr.value, '$.title')), lower(sqlc.narg(query))) > 0)));

-- name: UpdateSwarmGoal :exec
-- turn_id is the goal's own turn, so no other message's edit matches.
UPDATE swarm_requests SET goal = sqlc.arg(goal) WHERE turn_id = sqlc.arg(turn_id);

-- name: UpdateSwarmWorkers :exec
-- The copy taken before a delete writes the workers alone, which a retry that
-- reopens the record leaves as they are.
UPDATE swarm_requests SET workers_json = sqlc.arg(workers_json) WHERE id = sqlc.arg(id);

-- name: ListUnsettledSwarmRequests :many
-- A swarm that has ended is still followed while one of its workers works.
SELECT * FROM swarm_requests
WHERE state = 'open' OR workers_json LIKE '%"state":"working"%'
ORDER BY requested_at;

-- name: SelectSwarmTerminalSwitches :many
-- One to chat that did not complete leaves the session in its terminal, and one to
-- a terminal that failed or was cancelled leaves it in its chat.
SELECT created_at, completed_at, phase FROM session_interface_transitions
WHERE session_id = sqlc.arg(session_id)
    AND ((target_mode = 'tui' AND phase NOT IN ('failed', 'cancelled')) OR (source_mode = 'tui' AND phase <> 'completed'));

-- name: SelectSwarmUsageBefore :many
-- What a session used by then, for each model. An event with no time is left out,
-- and one from Goose, which keeps whole seconds, from the start of that second on.
SELECT ub.harness, mue.model_id,
    CAST(COUNT(*) AS INTEGER) AS event_count,
    CAST(COALESCE(SUM(mue.input_tokens), 0) AS INTEGER) AS input_tokens,
    CAST(COUNT(mue.input_tokens) AS INTEGER) AS known_input_count,
    CAST(COALESCE(SUM(mue.cached_input_tokens), 0) AS INTEGER) AS cached_input_tokens,
    CAST(COUNT(mue.cached_input_tokens) AS INTEGER) AS known_cached_input_count,
    CAST(COALESCE(SUM(mue.output_tokens), 0) AS INTEGER) AS output_tokens,
    CAST(COUNT(mue.output_tokens) AS INTEGER) AS known_output_count,
    CAST(COUNT(mue.estimated_cost_nanos) AS INTEGER) AS priced_event_count,
    CAST(COALESCE(SUM(mue.estimated_cost_nanos), 0) AS INTEGER) AS priced_total_nanos
FROM model_usage_events AS mue JOIN usage_bindings AS ub ON ub.id = mue.binding_id
WHERE ub.session_id = sqlc.arg(session_id) AND mue.created_at < sqlc.arg(before)
    AND (ub.harness <> 'goose' OR mue.created_at < sqlc.arg(before_second))
GROUP BY ub.harness, mue.model_id
ORDER BY SUM(mue.input_tokens + mue.output_tokens) DESC, ub.harness, mue.model_id;

-- name: CountSwarmUnplacedUsage :one
-- What that leaves out though it may be from before.
SELECT COUNT(*) FROM model_usage_events AS mue JOIN usage_bindings AS ub ON ub.id = mue.binding_id
WHERE ub.session_id = sqlc.arg(session_id) AND (mue.created_at IS NULL
    OR ub.harness = 'goose' AND mue.created_at >= sqlc.arg(before_second) AND mue.created_at < sqlc.arg(before));

-- name: UpdateSwarmRequest :execrows
-- was is the state the reading began from. A record a retry has reopened since
-- is left as it is, and read again.
UPDATE swarm_requests
SET recipient_session_id = sqlc.arg(recipient_session_id), state = sqlc.arg(state), reason = sqlc.arg(reason),
    reason_code = sqlc.arg(reason_code),
    stopped_by_session_id = sqlc.arg(stopped_by_session_id), result = sqlc.arg(result),
    workers_json = sqlc.arg(workers_json), ended_at = sqlc.arg(ended_at)
WHERE id = sqlc.arg(id) AND state = sqlc.arg(was);

-- name: SelectSwarmTurns :many
SELECT id, handled_by_session_id, state, requested_at, started_at, completed_at, stopped_at, stopped_by_session_id,
    batch_delivery_steer_id
FROM conversation_turns
WHERE id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(turn_ids) AS TEXT)) AS j);

-- name: SelectSwarmStopTargets :many
-- Marked ones too: a second press relies on the mark the first one made.
SELECT id, state FROM conversation_turns
WHERE handled_by_session_id = sqlc.arg(session_id) AND handled_by_review_id IS NULL
  AND state IN ('running', 'queued');

-- name: SelectSwarmOpenRequests :many
-- Each request no turn holds and when it was asked, as a woken agent's and AO's own
-- questions are. One a turn holds cannot outlive it: still pending once that
-- turn ends, it is stale.
SELECT request_id, created_at FROM conversation_activities
WHERE conversation_id = sqlc.arg(conversation_id) AND turn_id IS NULL
  AND kind IN ('approval', 'user_input') AND status = 'pending'
  AND NOT (kind = 'user_input' AND request_id GLOB 'ao-decision:*')
ORDER BY sequence;

-- name: SelectSwarmTurnStarts :many
SELECT id, started_at, rolled_back_at, promoted_to_turn_id FROM conversation_turns
WHERE conversation_id = sqlc.arg(conversation_id) AND started_at IS NOT NULL;

-- name: MarkSwarmTurnsStopped :many
UPDATE conversation_turns
SET stopped_at = sqlc.arg(stopped_at), stopped_by_session_id = sqlc.arg(stopped_by_session_id)
WHERE stopped_at IS NULL AND state IN ('queued', 'running')
  AND id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(turn_ids) AS TEXT)) AS j)
RETURNING id;

-- name: UnmarkSwarmTurnsStopped :exec
-- A turn that has ended keeps its mark: another press may be what ended it.
UPDATE conversation_turns
SET stopped_at = NULL, stopped_by_session_id = ''
WHERE state IN ('queued', 'running')
  AND id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(turn_ids) AS TEXT)) AS j);

-- name: SelectSwarmLastAnswer :one
SELECT text FROM conversation_messages
WHERE role = 'assistant' AND trim(text) <> ''
  AND turn_id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(turn_ids) AS TEXT)) AS j)
ORDER BY sequence DESC
LIMIT 1;

-- name: SelectSwarmSendsFrom :many
SELECT t.handled_by_session_id, m.sender_session_id, m.created_at
FROM conversation_messages AS m
JOIN conversation_turns AS t ON t.id = m.turn_id
JOIN sessions AS s ON s.id = t.handled_by_session_id
WHERE m.role = 'user' AND m.sender_session_id = sqlc.arg(sender_session_id)
  -- The literal term lets SQLite use the partial index on the sender.
  AND m.sender_session_id <> ''
  AND s.kind = 'worker' AND m.created_at >= sqlc.arg(since)
ORDER BY m.created_at;

-- name: SelectSwarmSendsTo :many
SELECT t.handled_by_session_id, m.sender_session_id, m.created_at
FROM conversation_messages AS m
JOIN conversation_turns AS t ON t.id = m.turn_id
WHERE m.role = 'user' AND t.handled_by_session_id = sqlc.arg(session_id)
ORDER BY m.created_at, m.sequence;

-- name: SelectSwarmSteersTo :many
-- What another session put into one of this session's running turns. It has no
-- message row; a queued message sent as a steer keeps its own, so it is left out.
-- It starts from the chats the session can have run a turn in, its own or the
-- project's, so that only their system entries are read, not every entry it made.
SELECT CAST(json_extract(NULLIF(a.detail_json, ''), '$.senderSessionId') AS TEXT) AS sender_session_id, a.created_at
FROM conversations AS c
CROSS JOIN conversation_activities AS a ON a.conversation_id = c.id AND a.kind = 'system'
CROSS JOIN conversation_turns AS t ON t.id = a.turn_id
WHERE t.handled_by_session_id = sqlc.arg(session_id)
  AND (c.session_id = sqlc.arg(session_id)
       OR c.scope = 'project'
          AND c.project_id = (SELECT s.project_id FROM sessions AS s WHERE s.id = sqlc.arg(session_id)))
  AND json_extract(NULLIF(a.detail_json, ''), '$.event') = 'steer'
  AND json_extract(NULLIF(a.detail_json, ''), '$.sourceTurnId') IS NULL
  AND json_extract(NULLIF(a.detail_json, ''), '$.senderSessionId') <> ''
ORDER BY a.created_at;

-- name: SelectSwarmSteersFrom :many
-- What sender put into a worker's running turn since then, on the session that ran
-- the turn, as SelectSwarmSendsFrom does for messages. It walks the chat of every
-- worker of the project, ended ones too, so it reads only the entries changed since
-- then. The sender sits inside an entry's detail, which no index reaches.
SELECT t.handled_by_session_id, a.created_at
FROM sessions AS s
CROSS JOIN conversations AS c ON c.session_id = s.id
CROSS JOIN conversation_activities AS a ON a.conversation_id = c.id AND a.updated_at >= sqlc.arg(since)
CROSS JOIN conversation_turns AS t ON t.id = a.turn_id AND t.handled_by_session_id = s.id
WHERE s.project_id = sqlc.arg(project_id) AND s.kind = 'worker'
  AND a.kind = 'system' AND a.created_at >= sqlc.arg(since)
  AND json_extract(NULLIF(a.detail_json, ''), '$.event') = 'steer'
  AND json_extract(NULLIF(a.detail_json, ''), '$.sourceTurnId') IS NULL
  AND json_extract(NULLIF(a.detail_json, ''), '$.senderSessionId') = CAST(sqlc.arg(sender_session_id) AS TEXT)
ORDER BY a.created_at;

-- name: SelectSwarmChildren :many
-- The literal term lets SQLite use the partial index on the parent.
SELECT id FROM sessions
WHERE parent_session_id <> '' AND parent_session_id = sqlc.arg(parent_session_id)
  AND kind = 'worker' AND project_id = sqlc.arg(project_id)
ORDER BY created_at, id;

-- name: SelectSwarmChildFacts :many
SELECT CAST(id AS TEXT) FROM sessions
WHERE parent_session_id <> '' AND kind = 'worker'
  AND parent_session_id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(session_ids) AS TEXT)) AS j)
ORDER BY id;

-- name: CountSwarmRetries :one
SELECT COUNT(*) FROM conversation_turns
WHERE retry_of_turn_id IS NOT NULL
  AND handled_by_session_id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(session_ids) AS TEXT)) AS j);

-- name: ReopenSwarmsForGoalRetry :exec
-- The goal's own turn sent again is followed again, stopped or not.
UPDATE swarm_requests
SET state = 'open', ended_at = NULL, reason = '', reason_code = '', stopped_by_session_id = ''
WHERE (state IN ('failed', 'stopped')
       AND turn_id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(turn_ids) AS TEXT)) AS j))
   OR (state = 'failed' AND EXISTS (
       SELECT 1 FROM json_each(swarm_requests.workers_json) AS w
       CROSS JOIN reports AS r ON r.session_id = json_extract(w.value, '$.sessionId')
       JOIN conversation_turns AS t ON t.id = r.delivered_turn_id
       WHERE json_extract(w.value, '$.reused') IS NULL
         AND r.delivery_state = 'acknowledged'
         AND r.created_at BETWEEN swarm_requests.requested_at AND swarm_requests.ended_at
         AND t.handled_by_session_id = swarm_requests.recipient_session_id
         AND (t.promoted_to_turn_id IS NULL OR t.batch_delivery_kind = 'drain')
         AND COALESCE(t.promoted_to_turn_id, t.id) IN (
             SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(turn_ids) AS TEXT)) AS j
         )));

-- name: SelectSwarmStartingTurns :many
-- The turns that started a session: the one whose entry records the spawn, or
-- that a spawn made with no turn running counts for, and the one that queued it.
SELECT CAST(COALESCE(a.turn_id, json_extract(NULLIF(a.detail_json, ''), '$.originTurnId')) AS TEXT) FROM conversation_activities AS a
WHERE a.provider_item_id = 'ao-action:session.spawned:' || CAST(sqlc.arg(session_id) AS TEXT)
  -- The literal term lets SQLite use the partial index on the item.
  AND a.provider_item_id <> ''
  AND COALESCE(a.turn_id, json_extract(NULLIF(a.detail_json, ''), '$.originTurnId')) IS NOT NULL
UNION
SELECT b.origin_turn_id FROM backlog_tasks AS b
WHERE b.session_id = CAST(sqlc.arg(session_id) AS TEXT) AND b.origin_turn_id <> '';

-- name: ReopenSwarmsForWorkerRetry :exec
-- A failed record is followed again for a worker it lists, and for one the next
-- reading would list: one started by the goal's turn or a retry of it, or by a
-- turn that a listed worker's report reached.
UPDATE swarm_requests
SET state = 'open', ended_at = NULL, reason = '', reason_code = ''
WHERE state = 'failed'
  AND (EXISTS (
         SELECT 1 FROM json_each(swarm_requests.workers_json) AS w
         WHERE json_extract(w.value, '$.sessionId') = CAST(sqlc.arg(session_id) AS TEXT)
           AND json_extract(w.value, '$.reused') IS NULL)
    OR swarm_requests.turn_id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(starting_turn_ids) AS TEXT)) AS j)
    OR EXISTS (
         SELECT 1 FROM json_each(swarm_requests.workers_json) AS w
         JOIN reports AS r ON r.session_id = json_extract(w.value, '$.sessionId')
         WHERE json_extract(w.value, '$.reused') IS NULL
           AND r.delivered_turn_id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(starting_turn_ids) AS TEXT)) AS j)));

-- name: SelectSwarmSubagentStarts :many
SELECT sessions.created_at FROM sessions
WHERE sessions.parent_session_id = sqlc.arg(session_id) AND kind = 'subagent'
UNION ALL
SELECT swarm_deleted_subagent_starts.created_at FROM swarm_deleted_subagent_starts
WHERE swarm_deleted_subagent_starts.parent_session_id = sqlc.arg(session_id);

-- name: SelectSwarmSessionFacts :many
SELECT CAST(id || ' ' || activity_state || ' ' || is_terminated || ' ' || provision_state || ' ' || updated_at AS TEXT)
FROM sessions
WHERE id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(session_ids) AS TEXT)) AS j)
ORDER BY id;

-- name: SelectSwarmTurnFacts :many
SELECT CAST(id || ' ' || state AS TEXT)
FROM conversation_turns
WHERE handled_by_session_id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(session_ids) AS TEXT)) AS j)
  AND requested_at >= sqlc.arg(since)
ORDER BY id;

-- name: SelectSwarmReportFacts :many
SELECT CAST(id || ' ' || delivery_state AS TEXT)
FROM reports
WHERE session_id IN (SELECT CAST(j.value AS TEXT) FROM json_each(CAST(sqlc.arg(session_ids) AS TEXT)) AS j)
ORDER BY id;

-- name: SelectSwarmBacklogFacts :many
SELECT CAST(id || ' ' || status AS TEXT)
FROM backlog_tasks
WHERE project_id = sqlc.arg(project_id) AND created_at >= sqlc.arg(since)
ORDER BY id;
