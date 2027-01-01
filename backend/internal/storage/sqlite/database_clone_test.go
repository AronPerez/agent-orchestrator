package sqlite

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const cloneTestRows = 200

// copyDatabase copies with no clone source, so it always uses the backup API.
func copyDatabase(ctx context.Context, db *sql.DB, target string, recoverLegacyStage bool) (string, error) {
	return copyDatabaseFrom(ctx, db, target, recoverLegacyStage, "")
}

// cloneMethod is what a copy that may clone reports on this file system.
func cloneMethod() string {
	if clonesHere() {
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
	execCloneTest(t, db, `
		CREATE TABLE goose_db_version (id INTEGER PRIMARY KEY, version_id INTEGER NOT NULL, is_applied INTEGER NOT NULL);
		INSERT INTO goose_db_version (version_id, is_applied) VALUES (1, 1);
		CREATE TABLE t (id INTEGER PRIMARY KEY, v BLOB);`)
	return db
}

// execCloneTest stands in for mustExec, which -race builds leave out.
func execCloneTest(t *testing.T, db *sql.DB, query string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query); err != nil {
		t.Fatal(err)
	}
}

func insertCloneTestRows(t *testing.T, db *sql.DB) {
	t.Helper()
	execCloneTest(t, db, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 200)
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

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &logs
}

// copyInSmallSteps makes the backup API report after every few pages.
func copyInSmallSteps(t *testing.T) {
	t.Helper()
	pages, interval := backupStepPages, copyProgressInterval
	backupStepPages, copyProgressInterval = 8, 0
	t.Cleanup(func() { backupStepPages, copyProgressInterval = pages, interval })
}

// requireCloneRefusal checks the logged reason for not using a clone. Without file
// identity the live database cannot be checked, so the reason is always that.
func requireCloneRefusal(t *testing.T, logs *bytes.Buffer, reason string) {
	t.Helper()
	if !updateCopyIdentitySupported {
		reason = errUpdateCopyIdentity.Error()
	}
	if !strings.Contains(logs.String(), "database clone not used") || !strings.Contains(logs.String(), reason) {
		t.Fatalf("the log does not say why the clone was not used, want %q: %s", reason, logs)
	}
}

func requireOrderedCopyReports(t *testing.T, reports []UpdateCopyProgress) {
	t.Helper()
	var done int64
	for i, p := range reports {
		if p.Method != "copy" || p.Total <= 0 || p.Done < done || p.Finished != (i == len(reports)-1) {
			t.Fatalf("report %d of %d = %+v after %d pages", i+1, len(reports), p, done)
		}
		done = p.Done
	}
	if last := reports[len(reports)-1]; last.Done != last.Total {
		t.Fatalf("last report = %+v, want every page", last)
	}
}

// setCloneDatabaseFile replaces the clone, and turns it on where the platform or the file
// system has none.
func setCloneDatabaseFile(t *testing.T, clone func(source, target string) error) {
	t.Helper()
	previous, supported, fileSystem := cloneDatabaseFile, cloneSupported, cloneFileSystem
	cloneDatabaseFile, cloneSupported, cloneFileSystem = clone, true, func(string) bool { return true }
	t.Cleanup(func() { cloneDatabaseFile, cloneSupported, cloneFileSystem = previous, supported, fileSystem })
}

// copyDatabaseFile stands in for a clone on every platform.
func copyDatabaseFile(source, target string) error {
	// Safe only in these tests, where no other process has the database open. Never read a live database
	// this way in product code: closing the file can drop this process's POSIX locks.
	body, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	return os.WriteFile(target, body, 0o600)
}

// requireCopyFrom copies db and checks the method, the rows, the mode, and that
// nothing is left beside the copy.
func requireCopyFrom(t *testing.T, db *sql.DB, dir, wantMethod string) {
	t.Helper()
	collecting, reports := collect(t.Context())
	finished := 0
	ctx := withUpdateCopyProgress(collecting, func(p UpdateCopyProgress) {
		reportUpdateCopy(collecting, p)
		if p.Finished {
			finished++
			if _, err := os.Stat(databaseCopyPath(dir)); err != nil {
				t.Errorf("reported finished before the copy was published: %v", err)
			}
		}
	})
	path, err := copyDatabaseFrom(ctx, db, databaseCopyPath(dir), false, dir)
	if err != nil {
		t.Fatal(err)
	}
	if finished != 1 {
		t.Fatalf("reported finished %d times, want once", finished)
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

func openReadOnlyDatabase(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", databaseURI(dir)+readOnlyPragmas)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	return db
}

func databaseFiles(t *testing.T, dir string) map[string]updateCopyFile {
	t.Helper()
	files, err := updateDatabaseFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestCopyDatabaseThroughAReadOnlyConnectionKeepsWALRows(t *testing.T) {
	dir := t.TempDir()
	insertCloneTestRows(t, newWALDatabase(t, dir, "&_pragma=wal_autocheckpoint(0)"))
	requireRowsInWAL(t, dir)
	setCloneDatabaseFile(t, func(string, string) error { return errors.ErrUnsupported })
	var before map[string]updateCopyFile
	if updateCopyIdentitySupported {
		before = databaseFiles(t, dir)
	}
	logs := captureLogs(t)
	path, err := copyDatabaseFrom(withReadOnlySnapshot(t.Context()), openReadOnlyDatabase(t, dir), databaseCopyPath(dir), false, dir)
	if err != nil {
		t.Fatal(err)
	}
	requireCopiedRows(t, path)
	requireCloneRefusal(t, logs, errors.ErrUnsupported.Error())
	if strings.Contains(logs.String(), "checkpoint refused") {
		t.Fatalf("a checkpoint was tried through a read-only connection: %s", logs)
	}
	if updateCopyIdentitySupported {
		if after := databaseFiles(t, dir); after[""] != before[""] || after["-wal"] != before["-wal"] {
			t.Fatalf("the copy changed the database files: %+v, want %+v", after, before)
		}
	}
}

func TestCopyDatabaseThroughAReadOnlyConnectionLeavesAnEmptyWALAlone(t *testing.T) {
	if !updateCopyIdentitySupported {
		t.Skip("requires host update file identity")
	}
	dir := t.TempDir()
	writer := newWALDatabase(t, dir, "")
	insertCloneTestRows(t, writer)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	// A read-only open while no daemon runs leaves an empty WAL behind.
	reader := openReadOnlyDatabase(t, dir)
	execCloneTest(t, reader, `SELECT count(*) FROM t`)
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if wal, ok := databaseFiles(t, dir)["-wal"]; !ok || wal.Size != 0 {
		t.Fatalf("fixture has no empty WAL: %+v, %t", wal, ok)
	}
	if !clonesHere() {
		setCloneDatabaseFile(t, copyDatabaseFile)
	}
	before := databaseFiles(t, dir)
	requireCopyFrom(t, openReadOnlyDatabase(t, dir), dir, "clone")
	if after := databaseFiles(t, dir); after["-wal"] != before["-wal"] || after[""] != before[""] {
		t.Fatalf("the copy changed the database files: %+v, want %+v", after, before)
	}
}

func TestCopyDatabaseForAHostUpdateKeepsReleaseOnlyRollback(t *testing.T) {
	if !updateCopyIdentitySupported {
		t.Skip("requires host update file identity")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir, release := filepath.Join(root, "data"), filepath.Join(root, "release")
	for _, path := range []string{dir, release} {
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writer := newWALDatabase(t, dir, "")
	insertCloneTestRows(t, writer)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	// A log with no valid frames, as from a writer killed in its first transaction.
	// Any checkpoint would truncate it.
	if err := os.WriteFile(filepath.Join(dir, "ao.db-wal"), make([]byte, 4096), 0o600); err != nil {
		t.Fatal(err)
	}
	setCloneDatabaseFile(t, copyDatabaseFile)
	update := &HostUpdateStartup{
		release: release,
		record:  hostUpdateRecord{DataDir: dir},
		state:   hostUpdateState{PID: os.Getpid(), Initial: databaseFiles(t, dir), BeforeWriter: true},
	}
	if err := update.snapshotBeforeOpeningWriter(t.Context(), dir, false); err != nil {
		t.Fatal(err)
	}
	requireCopiedRows(t, update.snapshotPath())
	if !update.unchangedBeforeWriter() {
		t.Fatalf("the snapshot changed the database files: %+v, want %+v", databaseFiles(t, dir), update.state.Initial)
	}
}

const killedHelperEnv = "AO_TEST_KILLED_HELPER"

// TestKilledHelper is the child process runKilledHelper starts, not a test.
func TestKilledHelper(t *testing.T) {
	step, dir, ok := strings.Cut(os.Getenv(killedHelperEnv), "=")
	if !ok {
		return
	}
	waitToBeKilled := func() {
		_, _ = os.Stdout.WriteString("ready\n")
		time.Sleep(time.Minute)
	}
	if step == "writer" {
		// ao.db alone then has the right size, ledger and number of rows, but old ones.
		db := newWALDatabase(t, dir, "&_pragma=wal_autocheckpoint(0)")
		insertCloneTestRows(t, db)
		execCloneTest(t, db, `PRAGMA wal_checkpoint(TRUNCATE)`)
		execCloneTest(t, db, `UPDATE t SET v = randomblob(500)`)
		execCloneTest(t, db, `UPDATE t SET v = randomblob(500)`)
		waitToBeKilled()
		return
	}
	useSomeClone(t)
	clone := cloneDatabaseFile
	setCloneDatabaseFile(t, func(source, target string) error {
		err := clone(source, target)
		if step == "join" && strings.HasSuffix(source, "-wal") {
			// As SQLite leaves the files once the rows moved and before the WAL is gone.
			uri := url.URL{Path: strings.TrimSuffix(target, "-wal")}
			joining, err := sql.Open("sqlite", "file:"+uri.EscapedPath())
			if err != nil {
				return err
			}
			execCloneTest(t, joining, `PRAGMA wal_checkpoint(PASSIVE)`)
			waitToBeKilled()
		}
		if filepath.Base(source) == step {
			waitToBeKilled()
		}
		return err
	})
	_ = startedHostUpdate(t, dir).snapshotBeforeOpeningWriter(t.Context(), dir, false)
}

// runKilledHelper kills a child process once it reached step: "writer", the file a
// host update snapshot just cloned, or "join" while that puts the WAL into the clone.
func runKilledHelper(t *testing.T, step, dir string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestKilledHelper$")
	child.Env = append(os.Environ(), killedHelperEnv+"="+step+"="+dir)
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	line, readErr := bufio.NewReader(stdout).ReadString('\n')
	killErr := child.Process.Kill()
	_ = child.Wait()
	if readErr != nil || killErr != nil || line != "ready\n" {
		t.Fatalf("the child was not killed after %q: %q, %v, %v", step, line, readErr, killErr)
	}
}

// killedWriterDataDir returns a data dir whose writer was killed with rows in the WAL.
func killedWriterDataDir(t *testing.T) string {
	t.Helper()
	if !updateCopyIdentitySupported {
		t.Skip("requires host update file identity")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runKilledHelper(t, "writer", dir)
	requireRowsInWAL(t, dir)
	return dir
}

// useSomeClone stands in for the clone where the tests have no real one. Closing ao.db
// drops this process's locks on it, so that waits for the end of the test.
func useSomeClone(t *testing.T) {
	t.Helper()
	if cloneMethod() == "clone" {
		return
	}
	setCloneDatabaseFile(t, func(source, target string) error {
		from, err := os.Open(source)
		if err != nil {
			return err
		}
		t.Cleanup(func() { _ = from.Close() })
		to, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(to, from)
		return errors.Join(err, to.Close())
	})
}

// startedHostUpdate keeps its state in dir: a killed child cannot remove a folder of its own.
func startedHostUpdate(t *testing.T, dir string) *HostUpdateStartup {
	t.Helper()
	return &HostUpdateStartup{
		release: dir,
		record:  hostUpdateRecord{DataDir: dir},
		state:   hostUpdateState{PID: os.Getpid(), Initial: databaseFiles(t, dir), BeforeWriter: true},
	}
}

// cloneTestContent reads every row of the database at path. Immutable ignores a WAL.
func cloneTestContent(t *testing.T, path string, immutable bool) string {
	t.Helper()
	uri := url.URL{Path: path}
	dsn := "file:" + uri.EscapedPath() + "?mode=ro"
	if immutable {
		dsn += "&immutable=1"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var content string
	if err := db.QueryRowContext(t.Context(), `SELECT group_concat(id || ':' || hex(v)) FROM t`).Scan(&content); err != nil {
		t.Fatal(err)
	}
	return content
}

func databaseFileBytes(t *testing.T, dir string) []byte {
	t.Helper()
	database, dbErr := os.ReadFile(filepath.Join(dir, "ao.db"))
	wal, walErr := os.ReadFile(filepath.Join(dir, "ao.db-wal"))
	if err := errors.Join(dbErr, walErr); err != nil {
		t.Fatal(err)
	}
	return append(database, wal...)
}

// requireHostUpdateSnapshot takes the snapshot and checks how it was made and that it
// is one finished file with the content want.
func requireHostUpdateSnapshot(t *testing.T, update *HostUpdateStartup, wantMethod, want string) *bytes.Buffer {
	t.Helper()
	logs := captureLogs(t)
	if err := update.snapshotBeforeOpeningWriter(t.Context(), update.record.DataDir, false); err != nil {
		t.Fatal(err)
	}
	requireCopiedRows(t, update.snapshotPath())
	if cloneTestContent(t, update.snapshotPath(), true) != want {
		t.Fatal("the snapshot does not hold what the live database showed")
	}
	if !strings.Contains(logs.String(), "method="+wantMethod) {
		t.Fatalf("the snapshot was not made by %s:\n%s", wantMethod, logs)
	}
	return logs
}

func TestHostUpdateClonesTheRowsAKilledWriterLeft(t *testing.T) {
	dir := killedWriterDataDir(t)
	path := filepath.Join(dir, "ao.db")
	useSomeClone(t)
	want := cloneTestContent(t, path, false)
	if cloneTestContent(t, path, true) == want {
		t.Fatal("fixture has no rows that are only in the WAL")
	}
	before, beforeBytes := databaseFiles(t, dir), databaseFileBytes(t, dir)
	update := startedHostUpdate(t, dir)
	requireHostUpdateSnapshot(t, update, "clone", want)
	if after := databaseFiles(t, dir); after[""] != before[""] || after["-wal"] != before["-wal"] || !update.unchangedBeforeWriter() {
		t.Fatalf("the snapshot changed the database files: %+v, want %+v", after, before)
	}
	if !bytes.Equal(databaseFileBytes(t, dir), beforeBytes) {
		t.Fatal("the snapshot changed what is in the database files")
	}
	if !hostUpdateRestoreSupported {
		return
	}
	writer, err := sql.Open("sqlite", databaseURI(dir)+pragmas)
	if err != nil {
		t.Fatal(err)
	}
	execCloneTest(t, writer, `DELETE FROM t WHERE id > 1`)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	update.state.BeforeWriter = false
	update.state.Failed = databaseFiles(t, dir)
	if err := update.restoreDatabase(t.Context()); err != nil {
		t.Fatal(err)
	}
	if cloneTestContent(t, path, false) != want {
		t.Fatal("going back did not bring back the rows that were only in the WAL")
	}
}

func TestHostUpdateCloneIgnoresATornWALEntryLikeTheLiveDatabase(t *testing.T) {
	dir := killedWriterDataDir(t)
	path := filepath.Join(dir, "ao.db")
	useSomeClone(t)
	whole := cloneTestContent(t, path, false)
	if err := os.Truncate(path+"-wal", databaseFiles(t, dir)["-wal"].Size-100); err != nil {
		t.Fatal(err)
	}
	torn := cloneTestContent(t, path, false)
	if torn == whole || torn == cloneTestContent(t, path, true) {
		t.Fatal("fixture does not show the commit before the torn one")
	}
	requireHostUpdateSnapshot(t, startedHostUpdate(t, dir), "clone", torn)
}

func TestHostUpdateClearsACloneKilledHalfway(t *testing.T) {
	for step, left := range map[string][]string{
		"ao.db":     {".partial"},
		"ao.db-wal": {".partial", ".partial-wal"},
		"join":      {".partial", ".partial-shm", ".partial-wal"},
	} {
		t.Run(step, func(t *testing.T) {
			dir := killedWriterDataDir(t)
			want := cloneTestContent(t, filepath.Join(dir, "ao.db"), false)
			interrupted := startedHostUpdate(t, dir)
			runKilledHelper(t, step, dir)
			found, err := filepath.Glob(filepath.Join(dir, "backups", "ao-before-update-*"))
			if err != nil || len(found) != len(left) {
				t.Fatalf("after the kill the backups folder has %v, %v; want one file for each of %v", found, err, left)
			}
			for i, suffix := range left {
				if !strings.HasSuffix(found[i], ".db"+suffix) {
					t.Fatalf("after the kill %s is there, want an unfinished %s", found[i], suffix)
				}
			}
			if !interrupted.unchangedBeforeWriter() {
				t.Fatal("the kill switched off going back to the previous version")
			}
			useSomeClone(t)
			requireHostUpdateSnapshot(t, startedHostUpdate(t, dir), "clone", want)
		})
	}
}

func TestHostUpdateCopiesWhereThePlatformCannotClone(t *testing.T) {
	dir := killedWriterDataDir(t)
	want := cloneTestContent(t, filepath.Join(dir, "ao.db"), false)
	setCloneDatabaseFile(t, func(string, string) error {
		t.Error("tried to clone on a platform without clones")
		return errors.ErrUnsupported
	})
	cloneSupported = false // restored by setCloneDatabaseFile
	logs := requireHostUpdateSnapshot(t, startedHostUpdate(t, dir), "copy", want)
	if strings.Contains(logs.String(), "database clone not used") {
		t.Fatalf("logged a clone that was never attempted: %s", logs)
	}
}

// A backup without the WAL's rows passes every other check, so each doubt must copy.
func TestHostUpdateCopiesWhenTheDatabaseAndItsWALCannotBothBeCloned(t *testing.T) {
	later := time.Now().Add(time.Hour)
	for _, tc := range []struct {
		name   string
		file   string // the clone that after runs behind
		after  func(t *testing.T, source, target string) error
		reason string
	}{
		{"ao.db fails", "ao.db", func(*testing.T, string, string) error { return syscall.ENOTSUP }, syscall.ENOTSUP.Error()},
		{"WAL fails", "ao.db-wal", func(*testing.T, string, string) error { return syscall.ENOTSUP }, syscall.ENOTSUP.Error()},
		{"WAL missing", "ao.db-wal", func(_ *testing.T, _, target string) error { return os.Remove(target) }, ".partial-wal"},
		{"WAL empty", "ao.db-wal", func(_ *testing.T, _, target string) error { return os.Truncate(target, 0) }, "the clone of ao.db-wal does not have its size"},
		{"WAL shorter", "ao.db-wal", func(_ *testing.T, _, target string) error { return os.Truncate(target, 4096*40) }, "the clone of ao.db-wal does not have its size"},
		{"ao.db changes", "ao.db", func(_ *testing.T, source, _ string) error { return os.Chtimes(source, later, later) }, "database changed while cloning it"},
		{"WAL changes", "ao.db-wal", func(_ *testing.T, source, _ string) error { return os.Chtimes(source, later, later) }, "database changed while cloning it"},
		{"only the WAL's change time moves", "ao.db-wal", func(_ *testing.T, source, _ string) error {
			info, err := os.Stat(source)
			if err != nil {
				return err
			}
			return os.Chtimes(source, info.ModTime(), info.ModTime())
		}, "database changed while cloning it"},
		{"journal appears", "ao.db-wal", func(_ *testing.T, source, _ string) error {
			return os.WriteFile(strings.TrimSuffix(source, "-wal")+"-journal", make([]byte, 512), 0o600)
		}, "database has a rollback journal"},
		{"WAL not folded", "ao.db-wal", func(t *testing.T, _, target string) error {
			uri := url.URL{Path: strings.TrimSuffix(target, "-wal")}
			other, err := sql.Open("sqlite", "file:"+uri.EscapedPath())
			if err != nil {
				return err
			}
			t.Cleanup(func() { _ = other.Close() })
			return other.PingContext(t.Context())
		}, "fold the cloned write-ahead log into the clone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := killedWriterDataDir(t)
			want := cloneTestContent(t, filepath.Join(dir, "ao.db"), false)
			useSomeClone(t)
			clone := cloneDatabaseFile
			setCloneDatabaseFile(t, func(source, target string) error {
				err := clone(source, target)
				if err == nil && filepath.Base(source) == tc.file {
					err = tc.after(t, source, target)
				}
				return err
			})
			logs := requireHostUpdateSnapshot(t, startedHostUpdate(t, dir), "copy", want)
			requireCloneRefusal(t, logs, tc.reason)
		})
	}
}

func TestHostUpdateCopiesWhenAWALAppearsWhileCloning(t *testing.T) {
	if !updateCopyIdentitySupported {
		t.Skip("requires host update file identity")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "ao.db")
	writer := newWALDatabase(t, dir, "")
	insertCloneTestRows(t, writer)
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	want := cloneTestContent(t, path, true)
	useSomeClone(t)
	clone := cloneDatabaseFile
	setCloneDatabaseFile(t, func(source, target string) error {
		return errors.Join(clone(source, target), os.WriteFile(source+"-wal", make([]byte, 4096), 0o600))
	})
	logs := requireHostUpdateSnapshot(t, startedHostUpdate(t, dir), "copy", want)
	requireCloneRefusal(t, logs, "database changed while cloning it")
}

// Each checkpoint tries to empty the WAL. It may only when ao.db had all its rows.
func TestHostUpdateHoldsBackAnotherConnectionBetweenTheTwoClones(t *testing.T) {
	for _, tc := range []struct {
		name    string
		moved   bool // every row of the WAL is in ao.db too, before the snapshot
		blocked [2]int
	}{
		{"rows only in the WAL", false, [2]int{1, 1}},
		{"rows already in ao.db", true, [2]int{0, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := killedWriterDataDir(t)
			path := filepath.Join(dir, "ao.db")
			update := startedHostUpdate(t, dir)
			other, err := sql.Open("sqlite", databaseURI(dir)+"?_pragma=busy_timeout(0)")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = other.Close() }()
			other.SetMaxOpenConns(1)
			checkpoint := func(mode string) (blocked int) {
				var frames, moved int
				if err := other.QueryRowContext(t.Context(), `PRAGMA wal_checkpoint(`+mode+`)`).Scan(&blocked, &frames, &moved); err != nil {
					t.Error(err)
				}
				return blocked
			}
			if tc.moved {
				checkpoint("PASSIVE")
				if cloneTestContent(t, path, true) != cloneTestContent(t, path, false) {
					t.Fatal("fixture still has rows that are only in the WAL")
				}
			}
			requireRowsInWAL(t, dir)
			useSomeClone(t)
			clone := cloneDatabaseFile
			setCloneDatabaseFile(t, func(source, target string) error {
				if filepath.Base(source) == "ao.db-wal" {
					var blocked [2]int
					blocked[0] = checkpoint("TRUNCATE")
					execCloneTest(t, other, `UPDATE t SET v = randomblob(500) WHERE id = 1`)
					blocked[1] = checkpoint("TRUNCATE")
					if blocked != tc.blocked {
						t.Errorf("emptying the WAL between the clones was blocked %v, want %v", blocked, tc.blocked)
					}
				}
				return clone(source, target)
			})
			logs := captureLogs(t)
			if err := update.snapshotBeforeOpeningWriter(t.Context(), dir, false); err != nil {
				t.Fatal(err)
			}
			requireCloneRefusal(t, logs, "the clone of ao.db-wal does not have its size")
			requireCopiedRows(t, update.snapshotPath())
			if cloneTestContent(t, update.snapshotPath(), true) != cloneTestContent(t, path, false) {
				t.Fatal("the snapshot does not hold what the live database shows")
			}
		})
	}
}

// dataDirContent identifies every file and folder below dir with what is in it.
func dataDirContent(t *testing.T, dir string) map[string]string {
	t.Helper()
	content := map[string]string{}
	if err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || path == dir {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			content[filepath.ToSlash(name)] = "folder"
			return nil
		}
		stamp, err := statUpdateCopyFile(path)
		if err != nil {
			return err
		}
		body, err := os.ReadFile(path)
		content[filepath.ToSlash(name)] = fmt.Sprintf("%+v %x", stamp, sha256.Sum256(body))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return content
}

// The snapshot's connection is the last one here. A writable one would then move the
// WAL into ao.db and delete it, as the end of the test shows.
func TestHostUpdateSnapshotLeavesTheWALWhenItClosesLast(t *testing.T) {
	for _, shm := range []string{"kept", "missing"} {
		t.Run("ao.db-shm "+shm, func(t *testing.T) {
			dir := killedWriterDataDir(t)
			useSomeClone(t)
			want := cloneTestContent(t, filepath.Join(dir, "ao.db"), false)
			if shm == "missing" {
				if err := os.Remove(filepath.Join(dir, "ao.db-shm")); err != nil {
					t.Fatal(err)
				}
			}
			update := startedHostUpdate(t, dir)
			update.release = t.TempDir()
			before := dataDirContent(t, dir)
			requireHostUpdateSnapshot(t, update, "clone", want)
			after := dataDirContent(t, dir)
			var touched []string
			for name := range before {
				if _, ok := after[name]; !ok {
					touched = append(touched, name+" is gone")
				}
			}
			for name, content := range after {
				if before[name] != content {
					touched = append(touched, name)
				}
			}
			slices.Sort(touched)
			if expected := []string{"ao.db-shm", "backups", "backups/.ao-before-update.json", "backups/.ao-update-copy.lock", "backups/ao-before-update.db"}; !slices.Equal(touched, expected) {
				t.Fatalf("new or changed in the data folder: %q, want %q", touched, expected)
			}
			writable, err := sql.Open("sqlite", databaseURI(dir))
			if err != nil {
				t.Fatal(err)
			}
			execCloneTest(t, writable, `SELECT count(*) FROM t`)
			if err := writable.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(dir, "ao.db-wal")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the fixture does not show a fold on close: %v", err)
			}
		})
	}
}

func TestCopyDatabaseNeverClonesAWALBesideAWriter(t *testing.T) {
	dir := t.TempDir()
	db := newWALDatabase(t, dir, "")
	insertCloneTestRows(t, db)
	execCloneTest(t, db, `PRAGMA busy_timeout(0)`)
	reader, err := openReadOnlyDatabase(t, dir).BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback() }()
	var rows int
	if err := reader.QueryRowContext(t.Context(), `SELECT count(*) FROM t`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	execCloneTest(t, db, `UPDATE t SET v = randomblob(500)`)
	setCloneDatabaseFile(t, func(string, string) error {
		t.Error("cloned although the WAL holds rows")
		return errors.ErrUnsupported
	})
	logs := captureLogs(t)
	requireCopyFrom(t, db, dir, "copy")
	requireCloneRefusal(t, logs, "the write-ahead log still holds changes")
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
		if err := copyDatabaseFile(source, target); err != nil {
			return err
		}
		later := time.Now().Add(time.Hour)
		return os.Chtimes(filepath.Join(dir, "ao.db"), later, later)
	})
	requireCopyFrom(t, db, dir, "copy")
}

func TestCopyDatabaseDiscardsACloneThatDoesNotMatchTheSource(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, path string) error{
		// One page too many: SQLite still reads the ledger, so only the size check sees it.
		"size": func(_ *testing.T, path string) error {
			info, err := os.Stat(path)
			if err != nil {
				return err
			}
			return os.Truncate(path, info.Size()+4096)
		},
		"ledger": func(t *testing.T, path string) error {
			uri := url.URL{Path: path}
			db, err := sql.Open("sqlite", "file:"+uri.EscapedPath())
			if err != nil {
				return err
			}
			execCloneTest(t, db, `UPDATE goose_db_version SET version_id = 2`)
			return db.Close()
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			db := newWALDatabase(t, dir, "")
			insertCloneTestRows(t, db)
			setCloneDatabaseFile(t, func(source, target string) error {
				if err := copyDatabaseFile(source, target); err != nil {
					return err
				}
				return damage(t, target)
			})
			requireCopyFrom(t, db, dir, "copy")
		})
	}
}

func TestCopyDatabaseDoesNotCloneWhenAFullCopyWouldNotFit(t *testing.T) {
	dir := t.TempDir()
	db := newWALDatabase(t, dir, "")
	insertCloneTestRows(t, db)
	var size int64
	if err := db.QueryRowContext(t.Context(), `SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()`).Scan(&size); err != nil {
		t.Fatal(err)
	}
	previous := cloneFreeSpace
	cloneFreeSpace = func(string) (int64, error) { return size - 1, nil }
	t.Cleanup(func() { cloneFreeSpace = previous })
	setCloneDatabaseFile(t, func(string, string) error {
		t.Error("cloned although a full copy would not fit")
		return errors.ErrUnsupported
	})
	logs := captureLogs(t)
	requireCopyFrom(t, db, dir, "copy")
	requireCloneRefusal(t, logs, "a full copy would not fit: it needs ")
}

func TestCopyDatabaseSaysWhenTheFreeSpaceIsUnknown(t *testing.T) {
	dir := t.TempDir()
	db := newWALDatabase(t, dir, "")
	insertCloneTestRows(t, db)
	previous := cloneFreeSpace
	cloneFreeSpace = func(string) (int64, error) { return 0, errors.New("statfs failed") }
	t.Cleanup(func() { cloneFreeSpace = previous })
	setCloneDatabaseFile(t, func(string, string) error {
		t.Error("cloned without knowing the free space")
		return errors.ErrUnsupported
	})
	logs := captureLogs(t)
	requireCopyFrom(t, db, dir, "copy")
	requireCloneRefusal(t, logs, "could not read the free space: statfs failed")
	if strings.Contains(logs.String(), "would not fit") {
		t.Fatalf("the log says the copy does not fit, which is not known: %s", logs)
	}
}

func TestCopyDatabaseSkipsTheCloneWhereThePlatformHasNone(t *testing.T) {
	dir := t.TempDir()
	db := newWALDatabase(t, dir, "&_pragma=wal_autocheckpoint(0)")
	insertCloneTestRows(t, db)
	setCloneDatabaseFile(t, func(string, string) error {
		t.Error("tried to clone on a platform without clones")
		return errors.ErrUnsupported
	})
	cloneSupported = false // restored by setCloneDatabaseFile
	logs := captureLogs(t)
	requireCopyFrom(t, db, dir, "copy")
	requireRowsInWAL(t, dir) // no checkpoint ran
	if strings.Contains(logs.String(), "database clone not used") {
		t.Fatalf("logged a clone that was never attempted: %s", logs)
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
	logs := captureLogs(t)
	path, err := copyDatabase(t.Context(), db, databaseCopyPath(dir), false)
	if err != nil {
		t.Fatal(err)
	}
	requireCopiedRows(t, path)
	if strings.Contains(logs.String(), "database clone not used") {
		t.Fatalf("logged a clone that was never attempted: %s", logs)
	}
}

func TestCopyDatabaseReportsProgressWhileCopying(t *testing.T) {
	dir := t.TempDir()
	db := newWALDatabase(t, dir, "")
	execCloneTest(t, db, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 2000)
		INSERT INTO t (v) SELECT randomblob(1024) FROM n`)
	setCloneDatabaseFile(t, func(string, string) error { return errors.ErrUnsupported })
	copyInSmallSteps(t)
	ctx, reports := collect(t.Context())
	if _, err := copyDatabaseFrom(ctx, db, databaseCopyPath(dir), false, dir); err != nil {
		t.Fatal(err)
	}
	if len(*reports) < 3 {
		t.Fatalf("got %d reports, want at least 3", len(*reports))
	}
	requireOrderedCopyReports(t, *reports)
}

func TestCopyDatabaseLimitsHowOftenItReports(t *testing.T) {
	dir := t.TempDir()
	db := newWALDatabase(t, dir, "")
	insertCloneTestRows(t, db)
	copyInSmallSteps(t)
	between := func(interval time.Duration) int {
		t.Helper()
		copyProgressInterval = interval // restored by copyInSmallSteps
		ctx, reports := collect(t.Context())
		if _, err := copyDatabase(ctx, db, databaseCopyPath(dir), false); err != nil {
			t.Fatal(err)
		}
		requireOrderedCopyReports(t, *reports)
		first, count := (*reports)[0], 0
		if first.Done == first.Total {
			t.Fatalf("first report = %+v, want a copy of several steps", first)
		}
		for _, p := range *reports {
			if p.Done > first.Done && p.Done < p.Total {
				count++
			}
		}
		return count
	}
	if got := between(0); got == 0 {
		t.Fatal("no report between the first and the last without a minimum interval")
	}
	if got := between(time.Hour); got != 0 {
		t.Fatalf("%d reports between the first and the last within the minimum interval, want none", got)
	}
}

func TestCopyDatabaseFinishesWhenAnotherConnectionWrites(t *testing.T) {
	dir := t.TempDir()
	db := newWALDatabase(t, dir, "")
	insertCloneTestRows(t, db)
	execCloneTest(t, db, `DELETE FROM t WHERE id = 1`)
	writer, err := sql.Open("sqlite", databaseURI(dir)+pragmas)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	copyInSmallSteps(t)
	var reports []UpdateCopyProgress
	ctx := withUpdateCopyProgress(t.Context(), func(p UpdateCopyProgress) {
		reports = append(reports, p)
		if len(reports) == 2 {
			// SQLite starts the copy again after this.
			execCloneTest(t, writer, `INSERT INTO t (v) VALUES (randomblob(500))`)
		}
	})
	path, err := copyDatabase(ctx, db, databaseCopyPath(dir), false)
	if err != nil {
		t.Fatal(err)
	}
	requireCopiedRows(t, path)
	requireOrderedCopyReports(t, reports)
}

func TestCopyDatabaseStopsWhenCancelled(t *testing.T) {
	dir := t.TempDir()
	db := newWALDatabase(t, dir, "")
	insertCloneTestRows(t, db)
	copyInSmallSteps(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx = withUpdateCopyProgress(ctx, func(p UpdateCopyProgress) {
		cancel()
		if p.Finished {
			t.Error("a cancelled copy finished")
		}
	})
	if _, err := copyDatabase(ctx, db, databaseCopyPath(dir), false); !errors.Is(err, context.Canceled) {
		t.Fatalf("copy error = %v, want cancelled", err)
	}
	left, err := filepath.Glob(filepath.Join(dir, "backups", "*.db*"))
	if err != nil || len(left) != 0 {
		t.Fatalf("a cancelled copy left %v, %v", left, err)
	}
}
