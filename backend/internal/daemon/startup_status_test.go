package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

func testStartupStatus(t *testing.T) (*startupStatus, string) {
	t.Helper()
	dir := t.TempDir()
	s := newStartupStatus(filepath.Join(dir, "running.json"), nil)
	s.now = func() time.Time {
		return time.Date(2026, 12, 31, 12, 40, 37, 5e8, time.FixedZone("PDT", -7*60*60))
	}
	return s, filepath.Join(dir, "starting.json")
}

func readStartupStatus(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read status file: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("decode status file %q: %v", data, err)
	}
	return got
}

func TestStartupStatusWritesBackupProgress(t *testing.T) {
	s, path := testStartupStatus(t)
	s.reportCopy(sqlite.UpdateCopyProgress{Method: "copy", Done: 40, Total: 100})

	got := readStartupStatus(t, path)
	if got["phase"] != "database_backup" || got["percent"] != float64(40) || got["pid"] != float64(os.Getpid()) || got["updatedAt"] != "2026-12-31T19:40:37Z" {
		t.Fatalf("status file = %v", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat status file: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("status file mode = %v, want 0600", info.Mode().Perm())
	}
}

func TestStartupStatusOmitsPercentForAClone(t *testing.T) {
	s, path := testStartupStatus(t)
	s.reportCopy(sqlite.UpdateCopyProgress{Method: "clone"})

	got := readStartupStatus(t, path)
	if _, ok := got["percent"]; ok || got["phase"] != "database_backup" {
		t.Fatalf("status file = %v, want a backup with no percent", got)
	}
}

func TestStartupStatusClearsWhenTheCopyFinishes(t *testing.T) {
	s, path := testStartupStatus(t)
	s.reportCopy(sqlite.UpdateCopyProgress{Method: "copy", Done: 40, Total: 100})
	s.reportCopy(sqlite.UpdateCopyProgress{Method: "copy", Done: 100, Total: 100, Finished: true})

	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("status file after a finished copy: stat error = %v, want not exist", err)
	}
}

func TestStartupStatusClearRemovesOnlyItsOwnFile(t *testing.T) {
	s, path := testStartupStatus(t)
	other := *s
	other.pid = s.pid + 1
	other.reportCopy(sqlite.UpdateCopyProgress{})

	s.clear()
	if got := readStartupStatus(t, path); got["pid"] != float64(other.pid) {
		t.Fatalf("status file = %v, want the other process's file untouched", got)
	}
	other.clear()
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("status file after its owner cleared it: stat error = %v, want not exist", err)
	}
}

func TestStartupStatusWithoutARunFileDoesNothing(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	var unset *startupStatus
	for _, s := range []*startupStatus{newStartupStatus("", nil), unset} {
		s.reportCopy(sqlite.UpdateCopyProgress{Method: "copy", Done: 1, Total: 2})
		s.clear()
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("a disabled status created %v", entries)
	}
}

func TestStartupStatusClampsThePercent(t *testing.T) {
	s, path := testStartupStatus(t)
	for done, want := range map[int64]float64{150: 99, 100: 99, -5: 0} {
		s.reportCopy(sqlite.UpdateCopyProgress{Method: "copy", Done: done, Total: 100})
		if got := readStartupStatus(t, path); got["percent"] != want {
			t.Fatalf("percent for %d of 100 pages = %v, want %v", done, got["percent"], want)
		}
	}
}

func TestStartupStatusLogsAFailedWriteOnce(t *testing.T) {
	var logs bytes.Buffer
	dir := filepath.Join(t.TempDir(), "missing")
	s := newStartupStatus(filepath.Join(dir, "running.json"), slog.New(slog.NewTextHandler(&logs, nil)))

	for done := range int64(3) {
		s.reportCopy(sqlite.UpdateCopyProgress{Method: "copy", Done: done, Total: 3})
	}

	got := logs.String()
	if strings.Count(got, "\n") != 1 || !strings.Contains(got, "level=WARN") || !strings.Contains(got, "starting.json") ||
		!strings.Contains(got, `msg="could not write the startup status file"`) {
		t.Fatalf("want one warning naming the status file, log:\n%s", got)
	}
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a failed write created %s: stat error = %v", dir, err)
	}
}
