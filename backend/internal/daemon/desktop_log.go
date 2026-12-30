package daemon

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/datadirlock"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// DrainDesktopLog consumes raw daemon output even if the log file fails.
func DrainDesktopLog(ctx context.Context, path string, input io.Reader, diagnostics io.Writer) {
	if err := writeDesktopLog(ctx, path, input); err != nil {
		_, _ = fmt.Fprintf(diagnostics, "AO: desktop daemon log capture failed: %v\n", err)
		_, _ = io.Copy(io.Discard, input)
	}
}

func writeDesktopLog(ctx context.Context, path string, input io.Reader) error {
	lock, err := datadirlock.AcquireNamed(ctx, filepath.Dir(path), filepath.Base(path)+".lock", 2*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()

	for _, name := range []string{path, path + ".1"} {
		if err := trimDesktopLog(name); err != nil {
			return err
		}
	}
	log, err := openRotatingLogFile(path, maxDaemonLogBytes)
	if err != nil {
		return err
	}
	defer func() {
		if log.file != nil {
			_ = log.file.Close()
		}
	}()
	// Hide WriterTo so raw output reaches the rotating writer in bounded chunks.
	_, err = io.Copy(log, struct{ io.Reader }{input})
	return err
}

func trimDesktopLog(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.Errorf("desktop daemon log is not a regular file: %s", path)
	}
	if info.Size() <= maxDaemonLogBytes {
		return nil
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()

	tail := make([]byte, maxDaemonLogBytes)
	if _, err := file.ReadAt(tail, info.Size()-maxDaemonLogBytes); err != nil {
		return err
	}
	if _, err := file.WriteAt(tail, 0); err != nil {
		return err
	}
	return file.Truncate(maxDaemonLogBytes)
}
