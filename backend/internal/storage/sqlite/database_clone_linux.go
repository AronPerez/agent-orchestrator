package sqlite

import (
	"os"

	"golang.org/x/sys/unix"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const platformCloneSupported = true

// btrfs only: on fast SSDs XFS's worst case is calculated to clone slower than copy, with no progress.
func platformCloneFileSystem(path string) bool {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return false
	}
	return uint32(stat.Type) == unix.BTRFS_SUPER_MAGIC //nolint:gosec // G115: a magic number; keep its bits.
}

// platformCloneDatabaseFile copies a file as a reflink. target must not exist. It is
// closed before this returns, on success and on an error, so a caller can later make it
// the live ao.db. On an error it is also removed.
func platformCloneDatabaseFile(source, target string) error {
	// NEVER close from, not on an error either: closing any descriptor of ao.db drops
	// every lock this process holds on it, and with them the protection of its open
	// SQLite connections (https://www.sqlite.org/howtocorrupt.html, section 2.2). It
	// stays open until the process ends. An os.File would be closed by Go itself.
	from, err := unix.Open(source, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	to, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := errors.Join(unix.IoctlFileClone(int(to.Fd()), from), to.Close()); err != nil {
		return errors.Join(err, os.Remove(target))
	}
	return nil
}
