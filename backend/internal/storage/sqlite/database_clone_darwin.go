//go:build darwin

package sqlite

import "golang.org/x/sys/unix"

// platformCloneDatabaseFile copies a file with APFS copy-on-write. target must not exist.
func platformCloneDatabaseFile(source, target string) error {
	return unix.Clonefile(source, target, unix.CLONE_NOFOLLOW)
}
