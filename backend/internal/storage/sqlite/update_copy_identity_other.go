//go:build !darwin && !linux

package sqlite

func statUpdateCopyFile(string) (updateCopyFile, error) {
	return updateCopyFile{}, errUpdateCopyIdentity
}

func updateCopyFreeSpace(string) (int64, error) {
	return 0, errUpdateCopyIdentity
}

const updateCopyIdentitySupported = false
