-- +goose Up
UPDATE sessions SET started_by_user = 1
WHERE kind = 'worker' AND parent_session_id = '' AND automation_run_id IS NULL
  AND (import_source <> '' OR (client_request_hash LIKE 'v1:%'
    AND id IN (SELECT session_id FROM session_telemetry WHERE created_by = 'user')));

-- +goose Down
SELECT 1;
