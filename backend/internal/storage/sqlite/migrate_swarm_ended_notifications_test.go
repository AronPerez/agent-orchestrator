//go:build !race

package sqlite

import (
	"database/sql"
	"slices"
	"testing"
)

const (
	beforeSwarmEndedNotifications = 20261225053208824
	swarmEndedNotifications       = 20261226003857048
)

// notificationRows is every column a notification had before the swarm ones, so
// a rebuild that drops or swaps one shows.
func notificationRows(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`
SELECT quote(id) || quote(session_id) || quote(project_id) || quote(pr_url) || quote(type) || quote(title) || quote(body) ||
       quote(status) || quote(created_at) || quote(resolved_at) || quote(dismissed_at) || quote(source_key) ||
       quote(decision_call_id) || quote(decision_origin_host_id)
FROM notifications ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestMigrationSwarmEndedNotificationsRoundTrip(t *testing.T) {
	db := openMigratedDatabaseCopy(t, beforeSwarmEndedNotifications)
	const at = "2026-12-20T08:00:00Z"
	if _, err := db.Exec(`
INSERT INTO sessions (id, num, kind, activity_last_at, created_at, updated_at)
VALUES ('standalone-1', 1, 'worker', ?, ?, ?);
INSERT INTO notifications (id, session_id, pr_url, type, title, body, status, created_at, resolved_at, dismissed_at, source_key)
VALUES ('input', 'standalone-1', '', 'needs_input', 'Asks', 'Which one?', 'unread', ?, NULL, NULL, ''),
       ('stalled', 'standalone-1', '', 'session_stalled', 'Stalled', '', 'read', ?, ?, ?, ''),
       ('ready', 'standalone-1', 'https://example.test/pr/1', 'ready_to_merge', 'Ready', '', 'unread', ?, NULL, NULL, ''),
       ('merged', 'standalone-1', 'https://example.test/pr/2', 'pr_merged', 'Merged', '', 'read', ?, NULL, NULL, 'merged:2'),
       ('closed', 'standalone-1', 'https://example.test/pr/3', 'pr_closed_unmerged', 'Closed', '', 'read', ?, NULL, NULL, 'closed:3'),
       ('approved', 'standalone-1', 'https://example.test/pr/4', 'review_completed', 'Approved', '', 'read', ?, NULL, NULL, 'review:4'),
       ('changes', 'standalone-1', 'https://example.test/pr/5', 'review_changes_requested', 'Changes', '', 'read', ?, NULL, NULL, 'review:5'),
       ('message', 'standalone-1', '', 'orchestrator_message', 'Update', 'Two
lines', 'unread', ?, NULL, NULL, 'tell:1'),
       ('reply', 'standalone-1', '', 'turn_finished', 'Replied', '', 'unread', ?, NULL, NULL, 'turn_finished:1');
INSERT INTO notifications (id, type, title, body, status, created_at, source_key, decision_call_id, decision_origin_host_id)
VALUES ('call', 'decision_needed', 'Decision needed', 'Which?', 'unread', ?, 'decision:dec_1', 'dec_1', 'h_1');`,
		at, at, at, at, at, at, at, at, at, at, at, at, at, at, at, at); err != nil {
		t.Fatal(err)
	}
	ended := func() error {
		_, err := db.Exec(`
INSERT INTO notifications (id, session_id, type, title, body, status, created_at, source_key, swarm_id, swarm_state)
VALUES ('swarm', NULL, 'swarm_ended', 'Goal', 'Finished', 'unread', ?, 'swarm_ended:swarm-1', 'swarm-1', 'done')`, at)
		return err
	}
	before := notificationRows(t, db)
	if ended() == nil {
		t.Fatal("swarm_ended was accepted before the migration")
	}

	upTo(t, db, swarmEndedNotifications)
	if after := notificationRows(t, db); !slices.Equal(before, after) {
		t.Fatalf("rows changed:\n%q\n%q", before, after)
	}
	var filled int
	if err := db.QueryRow(`SELECT count(*) FROM notifications WHERE swarm_id <> '' OR swarm_state <> ''`).Scan(&filled); err != nil {
		t.Fatal(err)
	}
	if filled != 0 {
		t.Fatalf("%d earlier rows were given a swarm", filled)
	}
	if err := ended(); err != nil {
		t.Fatalf("insert swarm_ended after migration: %v", err)
	}
	for _, index := range []string{
		"idx_notifications_status_history", "idx_notifications_history", "idx_notifications_unresolved",
		"idx_notifications_live_history", "idx_notifications_open_dedupe", "idx_notifications_source_dedupe",
		"idx_notifications_session", "idx_notifications_decision_call", "idx_notifications_project", "idx_notifications_pr_url",
	} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = ?`, index).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("index %s missing after migration", index)
		}
	}

	downTo(t, db, beforeSwarmEndedNotifications)
	if after := notificationRows(t, db); !slices.Equal(before, after) {
		t.Fatalf("rows changed on the way back:\n%q\n%q", before, after)
	}
}
