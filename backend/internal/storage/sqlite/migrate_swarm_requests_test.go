package sqlite

import "testing"

func TestMigrationSwarmRequestsRoundTrip(t *testing.T) {
	const before, after int64 = 20261224224125409, 20261224231312306
	db := openMigratedDatabaseCopy(t, before)
	count := func(query string) int {
		t.Helper()
		var n int
		if err := db.QueryRow(query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	added := func() int {
		return count(`SELECT count(*) FROM sqlite_master WHERE name IN ('swarm_requests', 'swarm_requests_requested', 'swarm_requests_project_removed', 'swarm_stop_mark_outlived')`) +
			count(`SELECT count(*) FROM pragma_table_info('conversation_turns') WHERE name IN ('stopped_at', 'stopped_by_session_id')`)
	}

	upTo(t, db, after)
	if got := added(); got != 6 {
		t.Fatalf("after up: %d of 6 objects", got)
	}
	downTo(t, db, before)
	if got := added(); got != 0 {
		t.Fatalf("after down: %d objects left", got)
	}
	upTo(t, db, after)
	if got := added(); got != 6 {
		t.Fatalf("after the second up: %d of 6 objects", got)
	}
}
