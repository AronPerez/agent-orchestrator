//go:build darwin || linux

package sqlite

import (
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
