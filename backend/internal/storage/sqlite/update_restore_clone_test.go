//go:build darwin || linux

package sqlite

import (
	"bytes"
	"database/sql"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

func newFailedUpdate(t *testing.T, more ...string) *HostUpdateStartup {
	t.Helper()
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
	db := newWALDatabase(t, dir, "")
	insertCloneTestRows(t, db)
	for _, query := range more {
		execCloneTest(t, db, query)
	}
	snapshot, err := copyDatabase(t.Context(), db, databaseCopyPath(dir), false)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := newUpdateCopyReceipt(dir, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	ledger, err := migrationLedgerDigest(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	execCloneTest(t, db, `DELETE FROM t; INSERT INTO goose_db_version (version_id, is_applied) VALUES (2, 1)`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return &HostUpdateStartup{
		release: release,
		record:  hostUpdateRecord{DataDir: dir},
		state:   hostUpdateState{Snapshot: receipt, Ledger: ledger, Failed: databaseFiles(t, dir)},
	}
}

func snapshotClone() func(source, target string) error {
	if cloneMethod() == "clone" {
		return platformCloneDatabaseFile
	}
	return copyDatabaseFile
}

func requireRestored(t *testing.T, update *HostUpdateStartup, wantMethod string) string {
	t.Helper()
	logs := captureLogs(t)
	if err := update.restoreDatabase(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(logs.String(), "method="+wantMethod) {
		t.Errorf("the log does not say method=%s: %s", wantMethod, logs)
	}
	live := filepath.Join(update.record.DataDir, "ao.db")
	requireCopiedRows(t, live)
	if ledger, err := snapshotLedger(t.Context(), live); err != nil || ledger != update.state.Ledger {
		t.Errorf("restored ledger = %q, %v; want the one from before the update", ledger, err)
	}
	if ledger, err := snapshotLedger(t.Context(), update.state.Converted); err != nil || ledger == update.state.Ledger {
		t.Errorf("the converted database was not kept: ledger %q, %v", ledger, err)
	}
	if left, err := filepath.Glob(filepath.Join(filepath.Dir(update.state.Converted), "*.partial")); err != nil || len(left) != 0 {
		t.Errorf("left beside the converted database: %v, %v", left, err)
	}
	return logs.String()
}

func TestHostUpdateRestoreClonesTheSnapshot(t *testing.T) {
	update := newFailedUpdate(t)
	var sources []string
	clone := snapshotClone()
	setCloneDatabaseFile(t, func(source, target string) error {
		sources = append(sources, source)
		return clone(source, target)
	})
	if logs := requireRestored(t, update, "clone"); strings.Contains(logs, "would not fit") {
		t.Errorf("the log says a full copy would not fit, but there is room: %s", logs)
	}
	if !slices.Equal(sources, []string{update.snapshotPath()}) {
		t.Fatalf("cloned %v, want only the snapshot", sources)
	}
	if err := update.verifySnapshot(t.Context()); err != nil {
		t.Fatalf("the clone changed the snapshot: %v", err)
	}
	requireCopiedRows(t, update.snapshotPath())
}

func TestHostUpdateRestoreCopiesWhenTheSnapshotCannotBeCloned(t *testing.T) {
	for name, clone := range map[string]func(source, target string) error{
		"refused": func(string, string) error { return unix.ENOTSUP },
		"unfinished": func(_, target string) error {
			return errors.Join(os.WriteFile(target, []byte("half a database"), 0o600), unix.EIO)
		},
		"another size": func(source, target string) error {
			info, err := os.Stat(source)
			if err != nil {
				return err
			}
			return errors.Join(copyDatabaseFile(source, target), os.Truncate(target, info.Size()+4096))
		},
		"snapshot touched meanwhile": func(source, target string) error {
			before, err := statUpdateCopyFile(source)
			// Some clocks tick slowly, so repeat until the change time moves.
			for after := before; err == nil && after == before; after, err = statUpdateCopyFile(source) {
				if err := os.Chmod(source, 0o600); err != nil {
					return err
				}
			}
			return errors.Join(err, copyDatabaseFile(source, target))
		},
	} {
		t.Run(name, func(t *testing.T) {
			update := newFailedUpdate(t)
			cloned := false
			setCloneDatabaseFile(t, func(source, target string) error {
				cloned = true
				return clone(source, target)
			})
			requireRestored(t, update, "copy")
			if !cloned {
				t.Fatal("no clone was tried")
			}
		})
	}
	t.Run("no clone on this platform", func(t *testing.T) {
		update := newFailedUpdate(t)
		setCloneDatabaseFile(t, func(string, string) error {
			t.Error("tried to clone on a platform without clones")
			return errors.ErrUnsupported
		})
		cloneSupported = false // restored by setCloneDatabaseFile
		requireRestored(t, update, "copy")
	})
}

func TestHostUpdateRestoreRefusesToCloneAChangedSnapshot(t *testing.T) {
	update := newFailedUpdate(t)
	setCloneDatabaseFile(t, snapshotClone())
	uri := url.URL{Path: update.snapshotPath()}
	db, err := sql.Open("sqlite", "file:"+uri.EscapedPath())
	if err != nil {
		t.Fatal(err)
	}
	execCloneTest(t, db, `UPDATE goose_db_version SET version_id = 3`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := update.verifySnapshot(t.Context()); err == nil || !strings.Contains(err.Error(), "snapshot identity changed") {
		t.Errorf("the changed file was not refused before the clone: %v", err)
	}
	logs := captureLogs(t)
	if err := update.restoreDatabase(t.Context()); err == nil || !strings.Contains(err.Error(), "does not match the original migration ledger") {
		t.Errorf("the clone of a changed snapshot was not refused: %v", err)
	}
	if !strings.Contains(logs.String(), "method=clone") {
		t.Errorf("the check did not run on a clone: %s", logs)
	}
	if update.state.Converted != "" || !maps.Equal(databaseFiles(t, update.record.DataDir), update.state.Failed) {
		t.Errorf("a refused going-back touched the live database: %+v", update.state)
	}
}

func TestHostUpdateRestoreNeedsNoRoomForAFullCopyWhenItClones(t *testing.T) {
	// Larger than the spare room, so that free space can be under a copy and over the floor.
	update := newFailedUpdate(t, `CREATE TABLE big (v BLOB); INSERT INTO big VALUES (zeroblob(16777216))`)
	setCloneDatabaseFile(t, snapshotClone())
	size := update.state.Snapshot.Copy.Size
	previous := cloneFreeSpace
	cloneFreeSpace = func(string) (int64, error) { return size - 1, nil }
	t.Cleanup(func() { cloneFreeSpace = previous })
	want := fmt.Sprintf("a full copy would not fit: it needs %d bytes and %d are free", size, size-1)
	for line := range strings.Lines(requireRestored(t, update, "clone")) {
		if strings.Contains(line, "method=clone") && strings.Contains(line, want) {
			return
		}
	}
	t.Errorf("no log line says both method=clone and %q", want)
}

func TestHostUpdateRestoreCopiesWhenThereIsNoRoomToRewriteTheFailedDatabase(t *testing.T) {
	update := newFailedUpdate(t)
	setCloneDatabaseFile(t, snapshotClone())
	previous := cloneFreeSpace
	cloneFreeSpace = func(string) (int64, error) { return updateRestoreSpareBytes - 1, nil }
	t.Cleanup(func() { cloneFreeSpace = previous })
	if logs := requireRestored(t, update, "copy"); !strings.Contains(logs, "too little room to go back by clone") {
		t.Errorf("the log does not say why the clone was not used: %s", logs)
	}
	files, err := filepath.Glob(filepath.Join(filepath.Dir(update.state.Converted), "*.db"))
	if err != nil || !slices.Equal(files, []string{update.state.Converted}) {
		t.Errorf("databases beside the converted one: %v, %v", files, err)
	}
}

func TestHostUpdateRestoreCountsTheLogAndTheJournal(t *testing.T) {
	failed := map[string]updateCopyFile{"": {Size: 1 << 30}, "-wal": {Size: 20 << 20}, "-journal": {Size: 1 << 20}}
	const need = 21<<20 + updateRestoreSpareBytes
	previous := cloneFreeSpace
	t.Cleanup(func() { cloneFreeSpace = previous })
	for free, enough := range map[int64]bool{need: true, need - 1: false} {
		cloneFreeSpace = func(string) (int64, error) { return free, nil }
		if err := checkRoomToFold("", failed); (err == nil) != enough {
			t.Errorf("%d bytes free: %v, want enough = %t", free, err, enough)
		}
	}
	cloneFreeSpace = func(string) (int64, error) { return 0, errors.New("statfs failed") }
	if err := checkRoomToFold("", failed); err == nil {
		t.Error("unknown free space counted as enough")
	}
}

func TestHostUpdateRestoreChangesNothingWhenNeitherCloneNorCopyFits(t *testing.T) {
	const childEnv = "AO_TEST_RESTORE_WITHOUT_ROOM"
	if os.Getenv(childEnv) == "" {
		// A process-wide file size limit stands in for a full disk; SQLite calls it "disk I/O error".
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.v", "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), childEnv+"=1")
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
		t.Logf("%s", output)
		return
	}
	update := newFailedUpdate(t)
	snapshot, err := os.ReadFile(update.snapshotPath())
	if err != nil {
		t.Fatal(err)
	}
	cloned := false
	setCloneDatabaseFile(t, func(_, target string) error {
		cloned = true
		return errors.Join(os.WriteFile(target, []byte("half a database"), 0o600), unix.ENOSPC)
	})
	signal.Ignore(unix.SIGXFSZ)
	limit := uint64(update.state.Snapshot.Copy.Size / 2)
	if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &unix.Rlimit{Cur: limit, Max: limit}); err != nil {
		t.Fatal(err)
	}
	err = update.restoreDatabase(t.Context())
	t.Logf("going back stopped with: %v", err)
	if err == nil {
		t.Fatal("went back although neither a clone nor a copy was possible")
	}
	if !cloned {
		t.Error("no clone was tried before the copy")
	}
	if update.state.Converted != "" || !maps.Equal(databaseFiles(t, update.record.DataDir), update.state.Failed) {
		t.Errorf("the live database was touched: %+v", update.state)
	}
	if err := update.verifySnapshot(t.Context()); err != nil {
		t.Errorf("the snapshot was touched: %v", err)
	}
	if after, err := os.ReadFile(update.snapshotPath()); err != nil || !bytes.Equal(after, snapshot) {
		t.Errorf("the snapshot has other bytes than before: %v", err)
	}
	left, err := filepath.Glob(filepath.Join(filepath.Dir(update.snapshotPath()), "ao-after-failed-update-*", "*"))
	t.Logf("left in the working folder: %v", left)
	for _, path := range left {
		if filepath.Base(path) != updateCopyStageLockName {
			t.Errorf("a half working copy stayed: %s", path)
		}
	}
	if err != nil {
		t.Error(err)
	}
}
