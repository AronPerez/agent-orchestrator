//go:build !darwin

package sqlite

import "github.com/aoagents/agent-orchestrator/backend/internal/errors"

func platformCloneDatabaseFile(string, string) error { return errors.ErrUnsupported }
