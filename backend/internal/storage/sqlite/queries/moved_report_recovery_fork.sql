-- name: ListMovedReportClaimsForRecovery :many
SELECT reports.id, reports.claim_token, reports.delivered_turn_id, reports.claimed_at,
       EXISTS (SELECT 1 FROM session_transfers AS transfer
               WHERE transfer.session_id = substr(reports.claim_token, 7) AND transfer.dest_session_id = '') AS move_pending
FROM reports
WHERE reports.delivery_state = 'claimed' AND reports.claim_token LIKE 'moved:%';

-- name: RequeueClaimsExceptMovedReports :execrows
UPDATE reports
SET delivery_state = 'pending', claim_token = '', claimed_at = NULL,
    maybe_sent = 1, moves_to_session_id = NULL,
    last_error = 'delivery claim recovered after daemon restart'
WHERE delivery_state = 'claimed' AND id NOT IN (sqlc.slice(protected_ids));

-- name: ExpireRecoveredMovedReports :execrows
UPDATE reports
SET delivery_state = 'pending', claim_token = '', claimed_at = NULL,
    maybe_sent = 1, moves_to_session_id = NULL,
    last_error = 'delivery claim recovered after daemon restart'
WHERE delivery_state = 'claimed' AND claim_token LIKE 'moved:%'
  AND claimed_at < sqlc.arg(service_started_at) AND claimed_at <= sqlc.arg(expired_at);

-- name: NextRecoveredMovedReport :one
SELECT claimed_at FROM reports
WHERE delivery_state = 'claimed' AND claim_token LIKE 'moved:%' AND claimed_at < sqlc.arg(service_started_at)
ORDER BY claimed_at LIMIT 1;
