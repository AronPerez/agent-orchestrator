package sqlite

import "testing"

const (
	decisionNotificationsMigration int64 = 20261118232626352
	beforeDecisionNotifications    int64 = 20261118195032454
)

func TestMigrationDecisionNotificationsRoundTrip(t *testing.T) {
	db := openMigratedDatabaseCopy(t, beforeDecisionNotifications)
	const timestamp = "2026-11-18T08:00:00Z"
	if _, err := db.Exec(`
INSERT INTO sessions (id, num, kind, activity_last_at, created_at, updated_at)
VALUES ('standalone-1', 1, 'worker', ?, ?, ?);
INSERT INTO notifications (
    id, session_id, project_id, pr_url, type, title, body, status,
    created_at, resolved_at, dismissed_at, source_key
) VALUES (
    'notice-1', 'standalone-1', NULL, 'https://github.com/acme/app/pull/42',
    'session_stalled', 'Stalled', 'Existing notification', 'read', ?, ?, NULL, 'stall:1'
);`, timestamp, timestamp, timestamp, timestamp, timestamp); err != nil {
		t.Fatal(err)
	}

	assertExisting := func() {
		t.Helper()
		var sessionID, prURL, typ, title, body, status, sourceKey string
		var projectID any
		if err := db.QueryRow(`
SELECT session_id, project_id, pr_url, type, title, body, status, source_key
FROM notifications WHERE id = 'notice-1'`).Scan(
			&sessionID, &projectID, &prURL, &typ, &title, &body, &status, &sourceKey,
		); err != nil {
			t.Fatal(err)
		}
		if sessionID != "standalone-1" || projectID != nil || prURL != "https://github.com/acme/app/pull/42" ||
			typ != "session_stalled" || title != "Stalled" || body != "Existing notification" ||
			status != "read" || sourceKey != "stall:1" {
			t.Fatalf("existing notification changed: session=%q project=%#v pr=%q type=%q title=%q body=%q status=%q source=%q",
				sessionID, projectID, prURL, typ, title, body, status, sourceKey)
		}
	}
	assertDecisionSchema := func() {
		t.Helper()
		var nullableSession, callColumn, originColumn, callIndex int
		if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('notifications') WHERE name = 'session_id' AND "notnull" = 0`).Scan(&nullableSession); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('notifications') WHERE name = 'decision_call_id' AND "notnull" = 1`).Scan(&callColumn); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('notifications') WHERE name = 'decision_origin_host_id' AND "notnull" = 1`).Scan(&originColumn); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_notifications_decision_call'`).Scan(&callIndex); err != nil {
			t.Fatal(err)
		}
		if nullableSession != 1 || callColumn != 1 || originColumn != 1 || callIndex != 1 {
			t.Fatalf("decision schema nullable session=%d call=%d origin=%d call index=%d",
				nullableSession, callColumn, originColumn, callIndex)
		}
		for _, name := range []string{
			"idx_notifications_status_history", "idx_notifications_history", "idx_notifications_unresolved",
			"idx_notifications_live_history", "idx_notifications_session", "idx_notifications_open_dedupe",
			"idx_notifications_source_dedupe",
		} {
			var n int
			if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, name).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 1 {
				t.Fatalf("index %s missing after migration", name)
			}
		}
	}

	upTo(t, db, decisionNotificationsMigration)
	assertDecisionSchema()
	assertExisting()

	if _, err := db.Exec(`
INSERT INTO notifications (
    id, session_id, type, title, body, status, created_at, source_key,
    decision_call_id, decision_origin_host_id
) VALUES ('decision-1', NULL, 'decision_needed', 'Decision needed · ao', 'Ship it?', 'unread', ?,
    'decision:dec_1', 'dec_1', 'h_origin')`, timestamp); err != nil {
		t.Fatalf("insert sessionless decision notification: %v", err)
	}
	if _, err := db.Exec(`
INSERT INTO notifications (
    id, session_id, type, title, status, created_at, decision_call_id, decision_origin_host_id
) VALUES ('decision-2', NULL, 'decision_needed', 'dup', 'unread', ?, 'dec_1', 'h_other')`, timestamp); err == nil {
		t.Fatal("second notification for the same call was accepted")
	}

	// Deleting the session cascades its own notifications but never a call's.
	// change_log rows reference the session without cascade; production clears
	// them first (Store.DeleteSession), so the test does too.
	if _, err := db.Exec(`DELETE FROM change_log WHERE session_id = 'standalone-1'; DELETE FROM sessions WHERE id = 'standalone-1'`); err != nil {
		t.Fatal(err)
	}
	var remaining []string
	if err := func() error {
		rows, err := db.Query(`SELECT id FROM notifications ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			remaining = append(remaining, id)
		}
		return rows.Err()
	}(); err != nil {
		t.Fatal(err)
	}
	if len(remaining) != 1 || remaining[0] != "decision-1" {
		t.Fatalf("after session delete remaining = %v, want [decision-1]", remaining)
	}

	// Restore a session row for the round trip.
	if _, err := db.Exec(`
INSERT INTO sessions (id, num, kind, activity_last_at, created_at, updated_at)
VALUES ('standalone-1', 1, 'worker', ?, ?, ?);
INSERT INTO notifications (id, session_id, project_id, pr_url, type, title, body, status, created_at, resolved_at, source_key)
VALUES ('notice-1', 'standalone-1', NULL, 'https://github.com/acme/app/pull/42', 'session_stalled', 'Stalled',
    'Existing notification', 'read', ?, ?, 'stall:1');`, timestamp, timestamp, timestamp, timestamp, timestamp); err != nil {
		t.Fatal(err)
	}

	downTo(t, db, beforeDecisionNotifications)
	var decisions, callColumn int
	if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE id = 'decision-1'`).Scan(&decisions); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('notifications') WHERE name = 'decision_call_id'`).Scan(&callColumn); err != nil {
		t.Fatal(err)
	}
	if decisions != 0 || callColumn != 0 {
		t.Fatalf("rollback kept decision rows=%d call column=%d", decisions, callColumn)
	}
	assertExisting()

	upTo(t, db, decisionNotificationsMigration)
	assertDecisionSchema()
	assertExisting()
}

func TestMigrationNotificationsRebuildsPreserveForkData(t *testing.T) {
	const beforeUpstreamV2Notifications int64 = 20261214200100000
	const latestNotificationRebuild int64 = 20261219200000000
	const timestamp = "2026-12-16T08:00:00Z"

	db := openMigratedDatabaseCopy(t, beforeUpstreamV2Notifications)
	if _, err := db.Exec(`
INSERT INTO sessions (id, num, kind, activity_last_at, created_at, updated_at)
VALUES ('sess-1', 1, 'worker', ?, ?, ?);
INSERT INTO notifications (
    id, session_id, project_id, pr_url, type, title, body, status, created_at, source_key
) VALUES
    ('n-input', 'sess-1', NULL, '', 'needs_input', 'Input', 'Body', 'unread', ?, ''),
    ('n-stalled', 'sess-1', NULL, '', 'session_stalled', 'Stalled', 'Body', 'read', ?, 'stall:1'),
    ('n-ready', 'sess-1', NULL, 'https://github.com/acme/app/pull/1', 'ready_to_merge', 'Ready', 'Body', 'unread', ?, ''),
    ('n-merged', 'sess-1', NULL, 'https://github.com/acme/app/pull/2', 'pr_merged', 'Merged', 'Body', 'read', ?, ''),
    ('n-closed', 'sess-1', NULL, 'https://github.com/acme/app/pull/3', 'pr_closed_unmerged', 'Closed', 'Body', 'read', ?, ''),
    ('n-revok', 'sess-1', NULL, 'https://github.com/acme/app/pull/4', 'review_completed', 'Review ok', 'Body', 'read', ?, ''),
    ('n-revchg', 'sess-1', NULL, 'https://github.com/acme/app/pull/5', 'review_changes_requested', 'Changes', 'Body', 'unread', ?, ''),
    ('n-apr', 'sess-1', NULL, '', 'browser_approval', 'Approval', 'Body', 'unread', ?, 'browser_approval:apr_1');
INSERT INTO notifications (
    id, session_id, project_id, pr_url, type, title, body, status, created_at, source_key,
    decision_call_id, decision_origin_host_id
) VALUES (
    'n-dec', NULL, NULL, '', 'decision_needed', 'Decision needed', 'Ship it?', 'unread', ?,
    'decision:dec_1', 'dec_1', 'h_origin'
);`, timestamp, timestamp, timestamp, timestamp, timestamp, timestamp, timestamp, timestamp, timestamp, timestamp, timestamp, timestamp); err != nil {
		t.Fatalf("seed fork notifications: %v", err)
	}

	upTo(t, db, latestNotificationRebuild)

	assertSchemaAndRows := func(expectRows bool) {
		t.Helper()
		var nullableSession, callCol, originCol, callIdx int
		if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('notifications') WHERE name = 'session_id' AND "notnull" = 0`).Scan(&nullableSession); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('notifications') WHERE name = 'decision_call_id' AND "notnull" = 1`).Scan(&callCol); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('notifications') WHERE name = 'decision_origin_host_id' AND "notnull" = 1`).Scan(&originCol); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_notifications_decision_call'`).Scan(&callIdx); err != nil {
			t.Fatal(err)
		}
		if nullableSession != 1 || callCol != 1 || originCol != 1 || callIdx != 1 {
			t.Fatalf("schema lost fork shape: nullable_session=%d call_col=%d origin_col=%d call_idx=%d",
				nullableSession, callCol, originCol, callIdx)
		}
		if expectRows {
			var gotCount int
			if err := db.QueryRow(`SELECT count(*) FROM notifications`).Scan(&gotCount); err != nil {
				t.Fatal(err)
			}
			if gotCount != 8 {
				t.Fatalf("row count after rebuilds = %d, want 8 (browser_approval retired)", gotCount)
			}
			var retired int
			if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE type = 'browser_approval'`).Scan(&retired); err != nil || retired != 0 {
				t.Fatalf("browser_approval rows survived: count=%d err=%v", retired, err)
			}
			var sessionID any
			var typ, callID, originHost string
			if err := db.QueryRow(`
SELECT session_id, type, decision_call_id, decision_origin_host_id
FROM notifications WHERE id = 'n-dec'`).Scan(&sessionID, &typ, &callID, &originHost); err != nil {
				t.Fatalf("decision row missing: %v", err)
			}
			if sessionID != nil || typ != "decision_needed" || callID != "dec_1" || originHost != "h_origin" {
				t.Fatalf("decision row mutated: session=%#v type=%q call=%q origin=%q", sessionID, typ, callID, originHost)
			}
			var stalled int
			if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE id = 'n-stalled' AND type = 'session_stalled'`).Scan(&stalled); err != nil || stalled != 1 {
				t.Fatalf("session_stalled row missing: count=%d err=%v", stalled, err)
			}
		}
		for _, kind := range []string{"session_stalled", "decision_needed", "orchestrator_message", "turn_finished"} {
			id := "check-" + kind
			if _, err := db.Exec(`
INSERT INTO notifications (id, session_id, type, title, status, created_at, source_key)
VALUES (?, NULL, ?, 't', 'read', ?, ?)`, id, kind, timestamp, "chk:"+kind); err != nil {
				t.Fatalf("CHECK rejected kind %q: %v", kind, err)
			}
		}
		if _, err := db.Exec(`
INSERT INTO notifications (id, session_id, type, title, status, created_at, source_key)
VALUES ('check-browser_approval', NULL, 'browser_approval', 't', 'read', ?, 'chk:browser_approval')`, timestamp); err == nil {
			t.Fatal("CHECK still accepted retired kind browser_approval")
		}
	}

	assertSchemaAndRows(true)

	freshDB := openMigratedDatabaseCopy(t, latestNotificationRebuild)
	_ = freshDB
	t.Run("fresh", func(t *testing.T) {
		db = openMigratedDatabaseCopy(t, latestNotificationRebuild)
		assertSchemaAndRows(false)
	})
}

func TestMigrationNotificationRebuildsDownAndUp(t *testing.T) {
	const before int64 = 20261214200100000
	const latest int64 = 20261219200000000
	const stamp = "2026-12-16T08:00:00Z"
	for _, fresh := range []bool{false, true} {
		t.Run(map[bool]string{false: "upgraded", true: "fresh"}[fresh], func(t *testing.T) {
			version := before
			if fresh {
				version = latest
			}
			db := openMigratedDatabaseCopy(t, version)
			if _, err := db.Exec(`INSERT INTO sessions (id, num, kind, activity_last_at, created_at, updated_at) VALUES ('s', 1, 'worker', ?, ?, ?);
INSERT INTO notifications (id, session_id, type, title, status, created_at, source_key, decision_call_id, decision_origin_host_id) VALUES
('decision', NULL, 'decision_needed', 'Decision', 'unread', ?, 'decision:1', 'call-1', 'host-1'),
('stalled', 's', 'session_stalled', 'Stalled', 'read', ?, 'stalled:1', '', ''),
('empty-1', NULL, 'decision_needed', 'Empty', 'read', ?, 'empty:1', '', ''),
('empty-2', NULL, 'decision_needed', 'Empty', 'read', ?, 'empty:2', '', '')`, stamp, stamp, stamp, stamp, stamp, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			if !fresh {
				upTo(t, db, latest)
			}
			check := func() {
				t.Helper()
				var session any
				var typ, call, origin string
				if err := db.QueryRow(`SELECT session_id, type, decision_call_id, decision_origin_host_id FROM notifications WHERE id='decision'`).Scan(&session, &typ, &call, &origin); err != nil {
					t.Fatal(err)
				}
				if session != nil || typ != "decision_needed" || call != "call-1" || origin != "host-1" {
					t.Fatalf("decision: %v %s %s %s", session, typ, call, origin)
				}
				var count int
				if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE (id='stalled' AND type='session_stalled' AND session_id='s') OR (id IN ('empty-1','empty-2') AND decision_call_id='')`).Scan(&count); err != nil || count != 3 {
					t.Fatalf("survivors=%d err=%v", count, err)
				}
				if _, err := db.Exec(`INSERT INTO notifications (id, type, title, status, created_at, source_key, decision_call_id) VALUES ('duplicate', 'decision_needed', 'Duplicate', 'read', ?, 'distinct', 'call-1')`, stamp); err == nil {
					t.Fatal("duplicate call accepted")
				}
			}
			check()
			if _, err := db.Exec(`INSERT INTO notifications (id, type, title, status, created_at, source_key) VALUES ('turn', 'turn_finished', 'Turn', 'read', ?, 'turn:1'), ('message', 'orchestrator_message', 'Message', 'read', ?, 'message:1')`, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			downTo(t, db, 20261219043000000)
			check()
			var count int
			if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE id='turn'`).Scan(&count); err != nil || count != 0 {
				t.Fatalf("turn survived: %d %v", count, err)
			}
			downTo(t, db, 20261216080113093)
			check()
			if _, err := db.Exec(`INSERT INTO notifications (id, type, title, status, created_at, source_key) VALUES ('browser', 'browser_approval', 'Browser', 'read', ?, 'browser:1')`, stamp); err != nil {
				t.Fatal(err)
			}
			downTo(t, db, before)
			check()
			if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE id='message'`).Scan(&count); err != nil || count != 0 {
				t.Fatalf("message survived: %d %v", count, err)
			}
			if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE id='browser'`).Scan(&count); err != nil || count != 1 {
				t.Fatalf("browser missing: %d %v", count, err)
			}
			upTo(t, db, latest)
			check()
			if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE id='browser'`).Scan(&count); err != nil || count != 0 {
				t.Fatalf("browser survived upgrade: %d %v", count, err)
			}
		})
	}
}
