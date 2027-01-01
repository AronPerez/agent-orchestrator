//go:build darwin || linux

package sqlite

import (
	"fmt"
	"math"
	"os"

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
	return updateCopyAvailableBytes(stat.Bavail, stat.Bsize)
}

func updateCopyAvailableBytes[T ~int32 | ~int64 | ~uint32](available uint64, blockSize T) (int64, error) {
	if available > math.MaxInt64 {
		return 0, errors.New("available filesystem block count exceeds the supported range")
	}
	blocks, size := int64(available), int64(blockSize)
	if size <= 0 || blocks > math.MaxInt64/size {
		return 0, errors.New("available filesystem byte count exceeds the supported range")
	}
	return blocks * size, nil
}

// checkCloneFileSizeLimit applies the process file size limit, which a clone ignores.
func checkCloneFileSizeLimit(bytes int64) error {
	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_FSIZE, &limit); err != nil {
		return errors.Errorf("could not read the file size limit: %w", err)
	}
	if bytes < 0 || limit.Cur < uint64(bytes) {
		return errors.Errorf("a full copy would not fit: it needs %d bytes and the file size limit is %d", bytes, limit.Cur)
	}
	return nil
}

func removeUpdateCopyFile(path string, _ updateCopyFile) error { return os.Remove(path) }

const updateCopyIdentitySupported = true
