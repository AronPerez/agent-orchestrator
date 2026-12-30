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

	path, err = selectDesktopLog(path)
	if err != nil {
		return err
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

func selectDesktopLog(path string) (string, error) {
	pending := filepath.Join(filepath.Dir(path), "desktop-daemon-upgrade.log")
	pendingExists := false
	for _, name := range []string{pending, pending + ".1"} {
		info, err := os.Lstat(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() || info.Size() > maxDaemonLogBytes {
			return "", errors.Errorf("invalid desktop upgrade log: %s", name)
		}
		pendingExists = true
	}
	if pendingExists {
		return pending, nil
	}

	owner := path + ".owned"
	ownerInfo, err := os.Lstat(owner)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	owned := ownerInfo != nil && ownerInfo.Mode().IsRegular()
	for _, name := range []string{path, path + ".1"} {
		info, err := os.Lstat(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", err
		}
		if !owned || !info.Mode().IsRegular() || info.Size() > maxDaemonLogBytes {
			return pending, nil
		}
	}
	if !owned {
		file, err := os.OpenFile(owner, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return "", err
		}
		if err := file.Close(); err != nil {
			return "", err
		}
	}
	return path, nil
}
