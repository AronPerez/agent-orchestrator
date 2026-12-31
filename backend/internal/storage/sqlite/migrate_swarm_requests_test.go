package sqlite

import (
	"strings"
	"testing"

	"github.com/pressly/goose/v3"
)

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

func TestDeletedSubagentStartsFollowParentLifetime(t *testing.T) {
	const before, version int64 = 20261229090644238, 20261231080914620
	db := openMigratedDatabaseCopy(t, before)
	const at = "2026-12-30T08:00:00.123456789Z"
	forkMustExec(t, db, "INSERT INTO projects (id, path, registered_at) VALUES ('app', '/app', ?)", at)
	forkMustExec(t, db, `INSERT INTO sessions (id, project_id, num, kind, parent_session_id, is_terminated, activity_state, created_at, updated_at, activity_last_at)
		VALUES ('app-1', 'app', 1, 'worker', '', 1, 'idle', ?, ?, ?),
		       ('app-2', 'app', 2, 'subagent', 'app-1', 1, 'idle', ?, ?, ?)`, at, at, at, at, at, at)
	upTo(t, db, version)
	const starts = "SELECT count(*) FROM swarm_deleted_subagent_starts"
	forkMustExec(t, db, "DELETE FROM change_log WHERE session_id IN ('app-1','app-2')")
	const removeChild = "DELETE FROM sessions WHERE id = 'app-2'"
	forkMustExec(t, db, "SAVEPOINT removal")
	forkMustExec(t, db, removeChild)
	forkMustExec(t, db, "ROLLBACK TO removal")
	forkMustExec(t, db, "RELEASE removal")
	if forkCount(t, db, starts) != 0 {
		t.Fatal("rolled-back deletion left a subagent start")
	}
	forkMustExec(t, db, removeChild)
	gooseMu.Lock()
	err := goose.DownTo(db, "migrations", version-1)
	gooseMu.Unlock()
	if err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
		t.Fatalf("downgrade with a retained start = %v, want refusal", err)
	}
	if forkCount(t, db, starts+" WHERE parent_session_id = 'app-1' AND created_at = '"+at+"'") != 1 {
		t.Fatal("lost the original subagent start")
	}
	forkMustExec(t, db, "DELETE FROM sessions WHERE id = 'app-1'")
	if forkCount(t, db, starts) != 0 {
		t.Fatal("deleted parent left a subagent start")
	}
	downTo(t, db, version-1)
}
