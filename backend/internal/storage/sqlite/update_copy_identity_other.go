//go:build !darwin && !linux && !windows

package sqlite

func statUpdateCopyFile(string) (updateCopyFile, error) {
	return updateCopyFile{}, errUpdateCopyIdentity
}

func updateCopyFreeSpace(string) (int64, error) {
	return 0, errUpdateCopyIdentity
}

func removeUpdateCopyFile(string, updateCopyFile) error { return errUpdateCopyIdentity }

const updateCopyIdentitySupported = false
