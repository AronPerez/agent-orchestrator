//go:build !darwin && !linux

package sqlite

import "os"

const hostUpdateRestoreSupported = false

func exchangeHostDatabases(_, _ string) error { return errUpdateCopyIdentity }

func lockHostInstallation(_ string, _ bool) (*os.File, error) {
	return nil, errUpdateCopyIdentity
}
