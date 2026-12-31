//go:build darwin || linux

package sqlite

import (
	"fmt"
	"math"

	"golang.org/x/sys/unix"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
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
	return updateCopyAvailableBytes(stat.Bavail, int64(stat.Bsize))
}

func updateCopyAvailableBytes(available uint64, blockSize int64) (int64, error) {
	if available > math.MaxInt64 {
		return 0, errors.New("available filesystem block count exceeds the supported range")
	}
	blocks := int64(available)
	if blockSize <= 0 || blocks > math.MaxInt64/blockSize {
		return 0, errors.New("available filesystem byte count exceeds the supported range")
	}
	return blocks * blockSize, nil
}

const updateCopyIdentitySupported = true
