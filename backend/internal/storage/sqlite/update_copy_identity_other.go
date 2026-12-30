//go:build !darwin && !linux

package sqlite

func statUpdateCopyFile(string) (updateCopyFile, error) {
	return updateCopyFile{}, errUpdateCopyIdentity
}

const updateCopyIdentitySupported = false
