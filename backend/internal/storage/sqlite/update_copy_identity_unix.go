//go:build darwin || linux

package sqlite

import (
	"fmt"

	"golang.org/x/sys/unix"
)

func statUpdateCopyFile(path string) (updateCopyFile, error) {
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		return updateCopyFile{}, err
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Nlink != 1 {
		return updateCopyFile{}, errUpdateCopyIdentity
	}
	return updateCopyFile{
		Device: fmt.Sprint(stat.Dev), Inode: stat.Ino, Size: stat.Size,
		Modified: stat.Mtim.Nano(), Changed: stat.Ctim.Nano(),
	}, nil
}

func updateCopyFreeSpace(path string) (int64, error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return 0, err
	}
	return int64(stat.Bavail) * int64(stat.Bsize), nil
}

const updateCopyIdentitySupported = true
