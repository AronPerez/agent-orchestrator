//go:build !darwin && !linux

package sqlite

import "github.com/aoagents/agent-orchestrator/backend/internal/errors"

const platformCloneSupported = false

func platformCloneFileSystem(string) bool { return false }

func platformCloneDatabaseFile(string, string) error { return errors.ErrUnsupported }

// checkCloneFileSizeLimit has nothing to check where files are never cloned.
func checkCloneFileSizeLimit(int64) error { return nil }
