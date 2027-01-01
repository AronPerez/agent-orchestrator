//go:build darwin || linux

package sqlite

import (
	"database/sql"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

const secondWriterEnv = "AO_TEST_SECOND_WRITER_DIR"

// TestSecondWriterHelper is the second process of the test below, not a test.
func TestSecondWriterHelper(t *testing.T) {
	dir := os.Getenv(secondWriterEnv)
	if dir == "" {
		return
	}
	file, err := os.Open(filepath.Join(dir, "ao.db"))
	if err != nil {
		t.Fatal(err)
	}
	// The bytes SQLite locks for as long as a connection uses the database:
	// SHARED_FIRST and SHARED_SIZE in its os.h.
	lock := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart, Start: 0x40000002, Len: 510}
	if err := unix.FcntlFlock(file.Fd(), unix.F_GETLK, &lock); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	held := lock.Type != unix.F_UNLCK && int(lock.Pid) == os.Getppid()
	db, err := sql.Open("sqlite", databaseURI(dir)+"?mode=rw&_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(t.Context(), `BEGIN IMMEDIATE`)
	fmt.Printf("lock held: %t, write refused: %t (%v)\n", held, err != nil, err)
}

// A process that closes any descriptor of ao.db drops all its locks on it, those of its
// SQLite connections too (https://www.sqlite.org/howtocorrupt.html, section 2.2), also
// where the file system then refuses the clone. In WAL mode the write lock is on
// ao.db-shm and survives that, so only the lock on ao.db itself shows the mistake. In
// DELETE mode the second writer gets in.
func TestCloneLiveDatabaseKeepsTheLocksOfThisProcess(t *testing.T) {
	for _, mode := range []string{"DELETE", "WAL"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			db := newWALDatabase(t, dir, "")
			insertCloneTestRows(t, db)
			execCloneTest(t, db, `PRAGMA wal_checkpoint(TRUNCATE)`)
			execCloneTest(t, db, `PRAGMA journal_mode=`+mode)
			execCloneTest(t, db, `BEGIN IMMEDIATE`)
			conn, err := openReadOnlyDatabase(t, dir).Conn(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			tried := false
			clone := cloneDatabaseFile
			setCloneDatabaseFile(t, func(source, target string) error {
				tried = true
				return clone(source, target)
			})
			partial := filepath.Join(dir, "clone.partial")
			if err := os.WriteFile(partial, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			err = cloneLiveDatabase(t.Context(), conn, dir, partial)
			if !tried || (clonesHere() && err != nil) {
				t.Fatalf("clone tried: %t, %v", tried, err)
			}
			second := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSecondWriterHelper$")
			second.Env = append(os.Environ(), secondWriterEnv+"="+dir)
			out, err := second.CombinedOutput()
			if err != nil {
				t.Fatalf("second process: %v\n%s", err, out)
			}
			if !strings.Contains(string(out), "lock held: true, write refused: true") {
				t.Fatalf("the clone dropped this process's locks: %s", out)
			}
		})
	}
}

func TestHostUpdateClonePassesQuickCheck(t *testing.T) {
	dir := killedWriterDataDir(t)
	useSomeClone(t)
	want := cloneTestContent(t, filepath.Join(dir, "ao.db"), false)
	update := startedHostUpdate(t, dir)
	requireHostUpdateSnapshot(t, update, "clone", want)
	uri := url.URL{Path: update.snapshotPath()}
	db, err := sql.Open("sqlite", "file:"+uri.EscapedPath()+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var result string
	if err := db.QueryRowContext(t.Context(), `PRAGMA quick_check`).Scan(&result); err != nil || result != "ok" {
		t.Fatalf("quick_check of the clone: %q, %v", result, err)
	}
}

// The app shows the report sent before a clone for its whole run: it must carry no percentage.
func TestHostUpdateReportsNoPercentageDuringAClone(t *testing.T) {
	dir := killedWriterDataDir(t)
	useSomeClone(t)
	ctx, reports := collect(t.Context())
	clones := 0
	clone := cloneDatabaseFile
	setCloneDatabaseFile(t, func(source, target string) error {
		clones++
		if !slices.Equal(*reports, []UpdateCopyProgress{{}}) {
			t.Errorf("reports when the clone of %s starts = %+v, want an empty one", filepath.Base(source), *reports)
		}
		return clone(source, target)
	})
	if err := startedHostUpdate(t, dir).snapshotBeforeOpeningWriter(ctx, dir, false); err != nil {
		t.Fatal(err)
	}
	if want := []UpdateCopyProgress{{}, {Method: "clone", Finished: true}}; clones != 2 || !slices.Equal(*reports, want) {
		t.Fatalf("%d files cloned, reports = %+v, want 2 and %+v", clones, *reports, want)
	}
}
