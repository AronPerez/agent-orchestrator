-- +goose Up
ALTER TABLE review ADD COLUMN idle_stopped_at TIMESTAMP;

-- review_cdc_update reports the idle stop itself: it also clears the handle.
-- +goose StatementBegin
CREATE TRIGGER review_idle_stop_cdc_update
AFTER UPDATE OF idle_stopped_at ON review
WHEN (OLD.idle_stopped_at IS NULL) <> (NEW.idle_stopped_at IS NULL)
    AND OLD.reviewer_handle_id = NEW.reviewer_handle_id
BEGIN
    INSERT INTO change_log (project_id, session_id, event_type, payload, created_at)
    SELECT s.project_id, NEW.session_id, 'session_updated',
        json_object(
            'id', NEW.session_id,
            'sessionId', NEW.session_id,
            'reviewId', NEW.id,
            'reviewSurface', json('true'),
            'harness', NEW.harness,
            'reviewerHandleId', NEW.reviewer_handle_id,
            'reviewerActivityState', NEW.reviewer_activity_state,
            'interfaceMode', NEW.interface_mode,
            'isArchived', json(CASE WHEN NEW.is_archived THEN 'true' ELSE 'false' END)
        ),
        CURRENT_TIMESTAMP
    FROM sessions s WHERE s.id = NEW.session_id;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER review_idle_stop_cdc_update;
ALTER TABLE review DROP COLUMN idle_stopped_at;
