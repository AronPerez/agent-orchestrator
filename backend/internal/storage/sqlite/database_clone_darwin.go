//go:build darwin

package sqlite

import (
	"golang.org/x/sys/unix"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const platformCloneSupported = true

// platformCloneDatabaseFile copies a file with APFS copy-on-write. target must not exist.
func platformCloneDatabaseFile(source, target string) error {
	return unix.Clonefile(source, target, unix.CLONE_NOFOLLOW)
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
