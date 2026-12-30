package daemon

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/datadirlock"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// DesktopLogName is the raw keep-alive capture file in app state.
const DesktopLogName = "desktop-daemon.log"

// DrainDesktopLog consumes raw daemon output even if the log file fails.
func DrainDesktopLog(ctx context.Context, stateDir string, input io.Reader, diagnostics io.Writer) {
	path := filepath.Join(stateDir, DesktopLogName)
	warned := false
	write := func(chunk []byte) {
		err := writeDesktopLogChunk(ctx, path, chunk)
		if err != nil && !warned {
			_, _ = fmt.Fprintf(diagnostics, "AO: desktop daemon log capture failed: %v\n", err)
			warned = true
		}
	}
	buf := make([]byte, 32<<10)
	for {
		n, err := input.Read(buf)
		if n > 0 {
			write(buf[:n])
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				_, _ = fmt.Fprintf(diagnostics, "AO: read desktop daemon output: %v\n", err)
			}
			return
		}
	}
}

func writeDesktopLogChunk(ctx context.Context, path string, chunk []byte) error {
	lock, err := datadirlock.AcquireNamed(ctx, filepath.Dir(path), filepath.Base(path)+".lock", 2*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()

	log, err := openRotatingLogFile(path, maxDaemonLogBytes)
	if err != nil {
		return err
	}
	defer func() {
		if log.file != nil {
			_ = log.file.Close()
		}
	}()
	_, err = log.Write(chunk)
	return err
}
