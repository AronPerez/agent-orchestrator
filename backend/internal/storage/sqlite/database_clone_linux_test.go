package sqlite

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// clonesHere says whether the tests' temp folders are on a file system that AO clones
// on. It asks the kernel and never the product code: a product that wrongly says no
// would then expect its own copy and pass. The job that mounts btrfs and XFS demands
// the clone instead, so a wrong no here cannot hide one either.
func clonesHere() bool {
	if os.Getenv("AO_TEST_DEMAND_CLONE") != "" {
		return true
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
	if kind := uint32(fs.Type); kind != unix.BTRFS_SUPER_MAGIC && kind != unix.XFS_SUPER_MAGIC {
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
