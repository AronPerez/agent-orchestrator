//go:build darwin || linux

package sqlite

import (
	"io"
	"os"

	"golang.org/x/sys/unix"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const hostUpdateRestoreSupported = true

func lockHostInstallation(path string, installer bool) (*os.File, error) {
	var file *os.File
	if installer {
		file = os.NewFile(9, path)
		if file == nil {
			return nil, errors.New("installer lock descriptor is missing")
		}
	} else {
		fd, err := unix.Open(path, unix.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
		if err != nil {
			return nil, err
		}
		file = os.NewFile(uintptr(fd), path)
	}
	opened, err := file.Stat()
	named, namedErr := os.Lstat(path)
	if err != nil || namedErr != nil || !opened.Mode().IsRegular() || opened.Mode().Perm() != 0o600 || !os.SameFile(opened, named) {
		_ = file.Close()
		return nil, errors.New("cannot verify the private installer lock")
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, errors.Errorf("acquire installer lock: %w", err)
	}
	return file, nil
}

// holdFailedDatabase takes the lock SQLite takes to have a database to itself, without opening
// it as one: closing an SQLite connection would fold the log into it. It fails while another
// connection is open, and none can read or write the database until the file is closed.
//
// The lock goes when this process closes any descriptor of the file, so nothing may open and
// close it while it is held. Cloning on macOS is by path, and opens none.
func holdFailedDatabase(path string) (io.Closer, error) {
	file, err := os.OpenFile(path, os.O_RDWR|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	// SQLite's lock bytes: pending, reserved and the shared range.
	lock := unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart, Start: 1 << 30, Len: 512}
	if err := unix.FcntlFlock(file.Fd(), unix.F_SETLK, &lock); err != nil {
		_ = file.Close()
		return nil, errors.Errorf("another program has the failed database open: %w", err)
	}
	return file, nil
}
