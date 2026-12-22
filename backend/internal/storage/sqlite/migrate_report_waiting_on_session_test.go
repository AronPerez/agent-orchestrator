package sqlite

import "testing"

func TestReportWaitingOnSessionMigratesUpAndDownWithReports(t *testing.T) {
	const before, version = 20261219210000000, 20261221062427408
	db := openMigratedDatabaseCopy(t, before)
	forkMustExec(t, db, `INSERT INTO projects (id, path, registered_at) VALUES ('web', '/tmp/web', CURRENT_TIMESTAMP)`)
	forkMustExec(t, db, `INSERT INTO sessions (id, project_id, num, harness, created_at, updated_at, activity_last_at)
		VALUES ('web-1', 'web', 1, 'claude-code', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`)
	forkMustExec(t, db, `INSERT INTO reports (id, session_id, project_id, state, note, created_at, available_at)
		VALUES ('r1', 'web-1', 'web', 'waiting', 'CI running', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`)

	upTo(t, db, version)
	var waitingOn string
	if err := db.QueryRow(`SELECT waiting_on_session_id FROM reports WHERE id = 'r1'`).Scan(&waitingOn); err != nil || waitingOn != "" {
		t.Fatalf("existing report waits on %q, %v; want an empty value", waitingOn, err)
	}
	forkMustExec(t, db, `UPDATE reports SET waiting_on_session_id = 'web-2' WHERE id = 'r1'`)

	downTo(t, db, before)
	var columns int
	var note string
	if err := db.QueryRow(`SELECT (SELECT COUNT(*) FROM pragma_table_info('reports') WHERE name = 'waiting_on_session_id'), note FROM reports WHERE id = 'r1'`).Scan(&columns, &note); err != nil || columns != 0 || note != "CI running" {
		t.Fatalf("after rollback: columns = %d, note = %q, %v; want the column gone and the report kept", columns, note, err)
	}
	upTo(t, db, version)
}
