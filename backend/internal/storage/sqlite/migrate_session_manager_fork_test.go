package sqlite

import (
	"database/sql"
	"maps"
	"slices"
	"testing"

	"github.com/pressly/goose/v3"
)

const forkSessionManager = 20261228011847976

func forkSessionManagerMigrate(t *testing.T, db *sql.DB, run func(*sql.DB, string, int64, ...goose.OptionsFunc) error, version int64) {
	t.Helper()
	gooseMu.Lock()
	defer gooseMu.Unlock()
	goose.SetBaseFS(migrationsFS)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatal(err)
	}
	if err := run(db, "migrations", version, goose.WithAllowMissing()); err != nil {
		t.Fatalf("migrate to %d: %v", version, err)
	}
}

func TestForkSessionManagerMigrationGoesDownAndUpAgain(t *testing.T) {
	db := openMigratedDatabaseCopy(t, forkSessionManager)
	const at = "2026-12-28T08:00:00Z"
	forkMustExec(t, db, `INSERT INTO projects (id, path, registered_at) VALUES ('web', '/tmp/web', ?)`, at)
	forkMustExec(t, db, `INSERT INTO sessions (id, project_id, kind, num, activity_state, is_terminated, created_at, updated_at, activity_last_at)
		VALUES ('web-1', 'web', 'worker', 1, 'idle', 0, ?, ?, ?), ('web-2', 'web', 'worker', 2, 'idle', 0, ?, ?, ?)`, at, at, at, at, at, at)
	forkMustExec(t, db, `INSERT INTO reports (id, session_id, project_id, state, note, created_at, available_at)
		VALUES ('report-1', 'web-1', 'web', 'checkpoint', 'Half way', ?, ?)`, at, at)

	changes := func() int {
		return forkCount(t, db, `SELECT COUNT(*) FROM change_log WHERE event_type = 'session_updated' AND session_id = 'web-1'`)
	}
	forkMustExec(t, db, `UPDATE sessions SET manager_session_id = 'web-2' WHERE id = 'web-1'`)
	if got := changes(); got != 1 {
		t.Fatalf("a changed manager published %d changes, want 1", got)
	}
	forkMustExec(t, db, `UPDATE sessions SET manager_session_id = 'web-2' WHERE id = 'web-1'`)
	if got := changes(); got != 1 {
		t.Fatalf("the same manager again published, %d changes in all, want 1", got)
	}

	columns := func() []string {
		return slices.Concat(forkColumns(t, db, "sessions"), forkColumns(t, db, "reports"), forkColumns(t, db, "manager_change_notices"))
	}
	upColumns, upObjects := columns(), forkSchemaObjects(t, db)
	forkSessionManagerMigrate(t, db, goose.DownTo, forkSessionManager-1)
	for table, column := range map[string]string{"sessions": "manager_session_id", "reports": "moves_to_session_id"} {
		if slices.Contains(forkColumns(t, db, table), column) {
			t.Errorf("%s.%s is still there after going back", table, column)
		}
	}
	if left := forkColumns(t, db, "manager_change_notices"); len(left) != 0 {
		t.Errorf("manager_change_notices is still there after going back: %v", left)
	}
	forkMustExec(t, db, `UPDATE sessions SET display_name = 'Renamed' WHERE id = 'web-1'`)
	if got := changes(); got != 2 {
		t.Fatalf("a rename after going back made %d changes in all, want 2", got)
	}
	if n := forkCount(t, db, `SELECT COUNT(*) FROM sessions`) + forkCount(t, db, `SELECT COUNT(*) FROM reports`); n != 3 {
		t.Fatalf("%d sessions and reports kept, want 3", n)
	}

	forkSessionManagerMigrate(t, db, goose.UpTo, forkSessionManager)
	if got := columns(); !slices.Equal(got, upColumns) {
		t.Errorf("columns after going up again = %v, want %v", got, upColumns)
	}
	if got := forkSchemaObjects(t, db); !maps.Equal(got, upObjects) {
		t.Error("indexes or triggers differ after going up again")
	}
	if n := forkCount(t, db, `SELECT COUNT(*) FROM sessions WHERE manager_session_id = ''`); n != 2 {
		t.Errorf("%d sessions report as started, want 2", n)
	}
}
