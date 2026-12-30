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

const desktopDaemonLogName = "desktop-daemon.log"

// DrainDesktopLog consumes raw daemon output even if the log file fails.
func DrainDesktopLog(ctx context.Context, stateDir string, input io.Reader, diagnostics io.Writer) {
	drainDesktopLog(ctx, filepath.Join(stateDir, desktopDaemonLogName), input, diagnostics, writeDesktopLogChunk)
}

func drainDesktopLog(ctx context.Context, path string, input io.Reader, diagnostics io.Writer, writeChunk func(context.Context, string, []byte) error) {
	warned, appendOnly := false, false
	write := func(chunk []byte) {
		var err error
		if !appendOnly {
			err = writeChunk(ctx, path, chunk)
			if errors.Is(err, datadirlock.ErrUnsupported) {
				_, _ = fmt.Fprintln(diagnostics, "AO: desktop daemon log size limit is off because this filesystem does not support file locking")
				appendOnly = true
			}
		}
		if appendOnly {
			err = appendDesktopLog(path, chunk)
		}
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

func appendDesktopLog(path string, chunk []byte) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	_, err = file.Write(chunk)
	return err
}

func writeDesktopLogChunk(ctx context.Context, path string, chunk []byte) error {
	lock, err := datadirlock.AcquireNamed(ctx, filepath.Dir(path), filepath.Base(path)+".lock", 2*time.Second)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Release() }()

	staging := path + ".tail.tmp"
	for _, name := range []string{path, path + ".1"} {
		if err := capDesktopLog(name, staging); err != nil {
			return errors.Errorf("cap %s: %w", filepath.Base(name), err)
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
	_, err = log.Write(chunk)
	return err
}

func capDesktopLog(path, staging string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("not a regular log file")
	}
	if info.Size() <= maxDaemonLogBytes {
		return nil
	}

	source, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = source.Close() }()
	if _, err := source.Seek(info.Size()-maxDaemonLogBytes, io.SeekStart); err != nil {
		return err
	}

	if err := os.Remove(staging); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	tail, err := os.OpenFile(staging, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		_ = tail.Close()
		_ = os.Remove(staging)
	}()
	if _, err := io.CopyN(tail, source, maxDaemonLogBytes); err != nil {
		return err
	}
	if err := tail.Sync(); err != nil {
		return err
	}
	if err := tail.Close(); err != nil {
		return err
	}
	if err := source.Close(); err != nil {
		return err
	}
	return os.Rename(staging, path)
}
