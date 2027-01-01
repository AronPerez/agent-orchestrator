package sqlite

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// clonesHere says whether an update must clone in the tests' temp folders. It never asks
// the product code: a product that wrongly says no would then expect its own copy and
// pass. The job that mounts btrfs and XFS says which it must be on each disk. Elsewhere
// this asks the kernel.
func clonesHere() bool {
	switch os.Getenv("AO_TEST_EXPECT_METHOD") {
	case "clone":
		return true
	case "copy":
		return false
	}
	dir, err := os.MkdirTemp("", "ao-clones-here-")
	if err != nil {
		return false
	}
	defer func() { _ = os.RemoveAll(dir) }()
	var fs unix.Statfs_t
	if err := unix.Statfs(dir, &fs); err != nil {
		return false
	}
	if uint32(fs.Type) != unix.BTRFS_SUPER_MAGIC {
		return false
	}
	source, target := filepath.Join(dir, "source"), filepath.Join(dir, "target")
	if err := os.WriteFile(source, make([]byte, 4096), 0o600); err != nil {
		return false
	}
	from, err := os.Open(source)
	if err != nil {
		return false
	}
	defer func() { _ = from.Close() }()
	to, err := os.Create(target)
	if err != nil {
		return false
	}
	defer func() { _ = to.Close() }()
	return unix.IoctlFileClone(int(to.Fd()), int(from.Fd())) == nil
}

// Everywhere but on btrfs an update must do what it always did: no clone, no checkpoint
// and no new log line.
func TestCopyDatabaseNeverTriesACloneOnAnotherFileSystem(t *testing.T) {
	dir := t.TempDir()
	db := newWALDatabase(t, dir, "&_pragma=wal_autocheckpoint(0)")
	insertCloneTestRows(t, db)
	setCloneDatabaseFile(t, func(string, string) error {
		t.Error("tried to clone on another file system")
		return unix.ENOTSUP
	})
	asked := ""
	cloneFileSystem = func(path string) bool { // restored by setCloneDatabaseFile
		asked = path
		if clonesHere() {
			path = "/proc" // stands in for another file system
		}
		return platformCloneFileSystem(path)
	}
	logs := captureLogs(t)
	requireCopyFrom(t, db, dir, "copy")
	requireRowsInWAL(t, dir) // no checkpoint ran
	if asked != filepath.Join(dir, "ao.db") || strings.Contains(logs.String(), "database clone not used") {
		t.Fatalf("asked about %q, logs: %s", asked, logs)
	}
}
