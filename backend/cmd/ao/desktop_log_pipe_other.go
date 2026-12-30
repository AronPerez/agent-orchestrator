//go:build !windows

package main

import (
	"io"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

func acceptDesktopLogPipe(string) (io.ReadCloser, error) {
	return nil, errors.New("desktop log named pipes require Windows")
}
