package sqlite

import (
	"os"

	"golang.org/x/sys/unix"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const platformCloneSupported = true

// platformCloneFileSystem says whether the file at path is on btrfs, the only file
// system an update clones on. XFS can clone too, but too slowly in the worst case, a file
// in one piece per 4 KiB page: 1 GiB took 17 s there and 2 s on btrfs (GitHub runner,
// kernel 7.0). Nothing can stop a clone, so a start could take longer than with the copy.
// Others are not tested. This copy is the only backup, so a clone that is silently wrong
// would cost the database.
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
	defer func() { _ = unix.Close(from) }() // RED ON PURPOSE: the forbidden close
	to, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := errors.Join(unix.IoctlFileClone(int(to.Fd()), from), to.Close()); err != nil {
		return errors.Join(err, os.Remove(target))
	}
	return nil
}
