package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const (
	forkLineageVersion                 int64 = 20261103045339017
	forkStalledVersion                 int64 = 20261117183702303
	forkDecisionNotificationVersion    int64 = 20261118232626352
	upstreamBrowserNotificationVersion int64 = 20261123180000000
	retireBrowserNotificationVersion   int64 = 20261216132855659
)

func prepareForkUpstreamUpgrade(ctx context.Context, db *sql.DB) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	writableSchemaUsed := false
	defer func() {
		_ = tx.Rollback()
		if writableSchemaUsed {
			_, _ = conn.ExecContext(context.Background(), `PRAGMA writable_schema = RESET`)
		}
	}()
	var ledger int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name='goose_db_version' AND type='table'`).Scan(&ledger); err != nil {
		return err
	}
	if ledger == 0 {
		return tx.Commit()
	}
	applied := func(version int64) (bool, error) {
		var value bool
		err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT is_applied FROM goose_db_version WHERE version_id=? ORDER BY id DESC LIMIT 1),0)`, version).Scan(&value)
		return value, err
	}
	lineageApplied, err := applied(forkLineageVersion)
	if err != nil {
		return err
	}
	var parentColumns int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('sessions') WHERE name='parent_session_id'`).Scan(&parentColumns); err != nil {
		return err
	}
	var sessionSchema string
	if parentColumns > 0 {
		if err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name='sessions'`).Scan(&sessionSchema); err != nil {
			return err
		}
	}
	const upstreamParent = "parent_session_id TEXT REFERENCES sessions (id) ON DELETE SET NULL"
	normalizeParent := strings.Contains(sessionSchema, upstreamParent)
	repairLineage := parentColumns > 0 && (!lineageApplied || normalizeParent)
	browserApplied, err := applied(upstreamBrowserNotificationVersion)
	if err != nil {
		return err
	}
	var notificationSchema string
	if browserApplied {
		if err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE type='table' AND name='notifications'`).Scan(&notificationSchema); err != nil {
			return err
		}
	}
	stalledApplied, err := applied(forkStalledVersion)
	if err != nil {
		return err
	}
	decisionApplied, err := applied(forkDecisionNotificationVersion)
	if err != nil {
		return err
	}
	retireBrowserApplied, err := applied(retireBrowserNotificationVersion)
	if err != nil {
		return err
	}
	missingBrowserApproval := !retireBrowserApplied && !strings.Contains(notificationSchema, "'browser_approval'")
	repairNotifications := browserApplied && (!stalledApplied || !decisionApplied || missingBrowserApproval)
	if !repairLineage && !repairNotifications {
		return tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA writable_schema = ON`); err != nil {
		return err
	}
	writableSchemaUsed = true
	if repairLineage {
		if normalizeParent {
			sessionSchema = strings.Replace(sessionSchema, upstreamParent, "parent_session_id TEXT NOT NULL DEFAULT ''", 1)
			if _, err := tx.ExecContext(ctx, `UPDATE sqlite_master SET sql=? WHERE type='table' AND name='sessions'`, sessionSchema); err != nil {
				return err
			}
		} else if !strings.Contains(sessionSchema, "parent_session_id TEXT NOT NULL DEFAULT ''") {
			return errors.New("unsupported sessions.parent_session_id shape; refusing lineage adoption")
		}
	}
	if repairNotifications {
		if !strings.Contains(notificationSchema, "'review_changes_requested'") {
			return errors.New("unsupported notifications type constraint; refusing upgrade")
		}
		kinds := []string{"session_stalled", "decision_needed"}
		if !retireBrowserApplied {
			kinds = append(kinds, "browser_approval")
		}
		for _, kind := range kinds {
			if !strings.Contains(notificationSchema, "'"+kind+"'") {
				notificationSchema = strings.Replace(notificationSchema, "'review_changes_requested'", "'review_changes_requested', '"+kind+"'", 1)
			}
		}
		notificationSchema = strings.Replace(notificationSchema, "session_id TEXT NOT NULL REFERENCES sessions(id)", "session_id TEXT REFERENCES sessions(id)", 1)
		if _, err := tx.ExecContext(ctx, `UPDATE sqlite_master SET sql=? WHERE type='table' AND name='notifications'`, notificationSchema); err != nil {
			return err
		}
	}
	var schemaVersion int
	if err := tx.QueryRowContext(ctx, `PRAGMA schema_version`).Scan(&schemaVersion); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA schema_version = %d`, schemaVersion+1)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `PRAGMA writable_schema = RESET`); err != nil {
		return err
	}
	if repairLineage {
		// IS NULL can be optimized away after the schema acquires NOT NULL.
		if _, err := tx.ExecContext(ctx, `UPDATE sessions SET parent_session_id='' WHERE typeof(parent_session_id) = 'null';
DROP INDEX IF EXISTS idx_sessions_parent;
CREATE INDEX idx_sessions_parent ON sessions(parent_session_id) WHERE parent_session_id <> '';
CREATE INDEX IF NOT EXISTS idx_messages_sender_created ON conversation_messages(sender_session_id,created_at) WHERE sender_session_id <> '';`); err != nil {
			return err
		}
		if !lineageApplied {
			if _, err := tx.ExecContext(ctx, `INSERT INTO goose_db_version(version_id,is_applied) VALUES(?,1)`, forkLineageVersion); err != nil {
				return err
			}
		}
	}
	if repairNotifications {
		var sessionNotNull int
		if err := tx.QueryRowContext(ctx, `SELECT "notnull" FROM pragma_table_info('notifications') WHERE name='session_id'`).Scan(&sessionNotNull); err != nil {
			return err
		}
		if sessionNotNull != 0 {
			return errors.New("unsupported notifications.session_id shape; refusing decision notification adoption")
		}
		for _, column := range []string{"decision_call_id", "decision_origin_host_id"} {
			var present int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('notifications') WHERE name=?`, column).Scan(&present); err != nil {
				return err
			}
			if present == 0 {
				if _, err := tx.ExecContext(ctx, `ALTER TABLE notifications ADD COLUMN `+column+` TEXT NOT NULL DEFAULT ''`); err != nil {
					return err
				}
			}
		}
		data, err := migrationsFS.ReadFile("migrations/20261123180000000_browser_approval_notifications.sql")
		if err != nil {
			return err
		}
		up, _, hasDown := strings.Cut(string(data), "-- +goose Down")
		indexStart := strings.Index(up, "CREATE INDEX idx_notifications_status_history")
		if !hasDown || indexStart < 0 {
			return errors.New("unexpected browser notification migration: missing index section")
		}
		indexes, _, hasEnd := strings.Cut(up[indexStart:], "-- +goose StatementEnd")
		if !hasEnd {
			return errors.New("unexpected browser notification migration: unterminated index section")
		}
		indexes = strings.ReplaceAll(indexes, "CREATE INDEX ", "CREATE INDEX IF NOT EXISTS ")
		indexes = strings.ReplaceAll(indexes, "CREATE UNIQUE INDEX ", "CREATE UNIQUE INDEX IF NOT EXISTS ")
		if _, err := tx.ExecContext(ctx, indexes); err != nil {
			return err
		}
		for _, receipt := range []struct {
			version int64
			applied bool
		}{{forkStalledVersion, stalledApplied}, {forkDecisionNotificationVersion, decisionApplied}} {
			if !receipt.applied {
				if _, err := tx.ExecContext(ctx, `INSERT INTO goose_db_version(version_id,is_applied) VALUES(?,1)`, receipt.version); err != nil {
					return err
				}
			}
		}
	}
	var integrity string
	if err := tx.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&integrity); err != nil {
		return err
	}
	if integrity != "ok" {
		return errors.Errorf("upstream compatibility integrity check: %s", integrity)
	}
	rows, err := tx.QueryContext(ctx, `PRAGMA foreign_key_check`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	invalid := rows.Next()
	readErr := rows.Err()
	closeErr := rows.Close()
	if invalid {
		return errors.New("upstream compatibility foreign key check failed")
	}
	if readErr != nil {
		return readErr
	}
	if closeErr != nil {
		return closeErr
	}
	return tx.Commit()
}
