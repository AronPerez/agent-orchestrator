package sqlite

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const cloneTestRows = 200

// cloneMethod is what a copy that may clone reports on this platform.
func cloneMethod() string {
	if runtime.GOOS == "darwin" {
		return "clone"
	}
	return "copy"
}

func newWALDatabase(t *testing.T, dir, extraPragmas string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", databaseURI(dir)+pragmas+extraPragmas)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	mustExec(t, db, `
		CREATE TABLE goose_db_version (id INTEGER PRIMARY KEY, version_id INTEGER NOT NULL, is_applied INTEGER NOT NULL);
		INSERT INTO goose_db_version (version_id, is_applied) VALUES (1, 1);
		CREATE TABLE t (id INTEGER PRIMARY KEY, v BLOB);`)
	return db
}

func insertCloneTestRows(t *testing.T, db *sql.DB) {
	t.Helper()
	mustExec(t, db, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 200)
		INSERT INTO t (v) SELECT randomblob(500) FROM n`)
}

func requireRowsInWAL(t *testing.T, dir string) {
	t.Helper()
	info, err := os.Stat(filepath.Join(dir, "ao.db-wal"))
	if err != nil || info.Size() == 0 {
		t.Fatalf("fixture has no rows in the WAL: %v, %v", info, err)
	}
}

func collect(ctx context.Context) (context.Context, *[]UpdateCopyProgress) {
	var reports []UpdateCopyProgress
	return withUpdateCopyProgress(ctx, func(p UpdateCopyProgress) { reports = append(reports, p) }), &reports
}

func setCloneDatabaseFile(t *testing.T, clone func(source, target string) error) {
	t.Helper()
	previous := cloneDatabaseFile
	cloneDatabaseFile = clone
	t.Cleanup(func() { cloneDatabaseFile = previous })
}

// requireCopyFrom copies db and checks the method, the rows, the mode, and that
// nothing is left beside the copy.
func requireCopyFrom(t *testing.T, db *sql.DB, dir, wantMethod string) {
	t.Helper()
	ctx, reports := collect(t.Context())
	path, err := copyDatabaseFrom(ctx, db, databaseCopyPath(dir), false, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(*reports) == 0 {
		t.Fatal("the copy reported no progress")
	}
	if last := (*reports)[len(*reports)-1]; last.Method != wantMethod || !last.Finished {
		t.Fatalf("last report = %+v, want a finished %q", last, wantMethod)
	}
	requireCopiedRows(t, path)
}

func requireCopiedRows(t *testing.T, path string) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("copy mode = %o, want 600", info.Mode().Perm())
	}
	uri := url.URL{Path: path}
	db, err := sql.Open("sqlite", "file:"+uri.EscapedPath()+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var rows int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM t`).Scan(&rows); err != nil || rows != cloneTestRows {
		t.Fatalf("copy has %d rows, %v; want %d", rows, err, cloneTestRows)
	}
	for _, pattern := range []string{"*-wal", "*-shm", "*-journal", "*.partial"} {
		left, err := filepath.Glob(filepath.Join(filepath.Dir(path), pattern))
		if err != nil || len(left) != 0 {
			t.Fatalf("left beside the copy: %v, %v", left, err)
		}
	}
}

func TestCopyDatabaseClonesAQuietWALDatabase(t *testing.T) {
	dir := t.TempDir()
	db := newWALDatabase(t, dir, "")
	insertCloneTestRows(t, db)
	requireCopyFrom(t, db, dir, cloneMethod())
}

func TestCopyDatabaseIncludesRowsStillInTheWAL(t *testing.T) {
	dir := t.TempDir()
	db := newWALDatabase(t, dir, "&_pragma=wal_autocheckpoint(0)")
	insertCloneTestRows(t, db)
	requireRowsInWAL(t, dir)
	requireCopyFrom(t, db, dir, cloneMethod())
}

func TestCopyDatabaseThroughAReadOnlyConnectionKeepsWALRows(t *testing.T) {
	dir := t.TempDir()
	insertCloneTestRows(t, newWALDatabase(t, dir, "&_pragma=wal_autocheckpoint(0)"))
	requireRowsInWAL(t, dir)
	db, err := sql.Open("sqlite", databaseURI(dir)+readOnlyPragmas)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	requireCopyFrom(t, db, dir, "copy")
}

func TestCopyDatabaseFallsBackWhenCloneIsUnsupported(t *testing.T) {
	// syscall rather than unix, which has no Windows build; the values are the same.
	for _, cloneErr := range []error{syscall.ENOTSUP, syscall.EXDEV, errors.ErrUnsupported} {
		t.Run(cloneErr.Error(), func(t *testing.T) {
			dir := t.TempDir()
			db := newWALDatabase(t, dir, "")
			insertCloneTestRows(t, db)
			setCloneDatabaseFile(t, func(string, string) error { return cloneErr })
			requireCopyFrom(t, db, dir, "copy")
		})
	}
}

func TestCopyDatabaseDiscardsACloneWhenTheSourceChanged(t *testing.T) {
	dir := t.TempDir()
	db := newWALDatabase(t, dir, "")
	insertCloneTestRows(t, db)
	setCloneDatabaseFile(t, func(source, target string) error {
		if err := platformCloneDatabaseFile(source, target); err != nil {
			return err
		}
		later := time.Now().Add(time.Hour)
		return os.Chtimes(filepath.Join(dir, "ao.db"), later, later)
	})
	requireCopyFrom(t, db, dir, "copy")
}

func TestCopyDatabaseDiscardsACloneThatDoesNotMatchTheSource(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, path string) error{
		"size": func(_ *testing.T, path string) error { return os.Truncate(path, 4096) },
		"ledger": func(t *testing.T, path string) error {
			uri := url.URL{Path: path}
			db, err := sql.Open("sqlite", "file:"+uri.EscapedPath())
			if err != nil {
				return err
			}
			mustExec(t, db, `UPDATE goose_db_version SET version_id = 2`)
			return db.Close()
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			db := newWALDatabase(t, dir, "")
			insertCloneTestRows(t, db)
			setCloneDatabaseFile(t, func(source, target string) error {
				body, err := os.ReadFile(source)
				if err != nil {
					return err
				}
				if err := os.WriteFile(target, body, 0o600); err != nil {
					return err
				}
				return damage(t, target)
			})
			requireCopyFrom(t, db, dir, "copy")
		})
	}
}

func TestCopyDatabaseWithoutALiveDirNeverClones(t *testing.T) {
	dir := t.TempDir()
	db := newWALDatabase(t, dir, "")
	insertCloneTestRows(t, db)
	setCloneDatabaseFile(t, func(string, string) error {
		t.Error("cloned without a live data directory")
		return errors.ErrUnsupported
	})
	path, err := copyDatabase(t.Context(), db, databaseCopyPath(dir), false)
	if err != nil {
		t.Fatal(err)
	}
	requireCopiedRows(t, path)
}
