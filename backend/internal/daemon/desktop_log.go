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
	adopted, warned := false, false
	write := func(chunk []byte) {
		err := writeDesktopLogChunk(ctx, path, &adopted, chunk)
		if err != nil && !warned {
			_, _ = fmt.Fprintf(diagnostics, "AO: desktop daemon log capture failed: %v\n", err)
			warned = true
		}
	}
	write(nil)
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

func writeDesktopLogChunk(ctx context.Context, path string, adopted *bool, chunk []byte) error {
	lock, err := datadirlock.AcquireNamed(ctx, filepath.Dir(path), filepath.Base(path)+".lock", 2*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()

	if !*adopted {
		for _, name := range []string{path, path + ".1"} {
			if err := trimDesktopLog(name); err != nil {
				return err
			}
		}
		*adopted = true
	}
	if len(chunk) == 0 {
		return nil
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
	_, err = log.Write(chunk)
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
