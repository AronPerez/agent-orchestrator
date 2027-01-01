package daemon

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/datadirlock"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

func testStartupStatus(t *testing.T) (*startupStatus, string) {
	t.Helper()
	dir := t.TempDir()
	s := newStartupStatus(filepath.Join(dir, "running.json"), nil)
	s.now = func() time.Time {
		return time.Date(2026, 12, 31, 12, 40, 37, 5e8, time.FixedZone("PDT", -7*60*60))
	}
	t.Cleanup(s.clear)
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
	other := newStartupStatus(filepath.Join(filepath.Dir(path), "running.json"), nil)
	other.pid = s.pid + 1
	t.Cleanup(other.clear)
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
	t.Cleanup(s.clear)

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

func requireNoStartupStatus(t *testing.T, path, when string) {
	t.Helper()
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("status file %s: stat error = %v, want not exist", when, err)
	}
}

// The desktop app ignores a status older than 15 seconds
// (STARTUP_PROGRESS_FRESH_MS in frontend/src/shared/daemon-startup-status.ts).
func TestStartupStatusStaysFreshInASilentStep(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, path := testStartupStatus(t)
		s.now = time.Now
		for copyNumber := range 2 {
			s.reportCopy(sqlite.UpdateCopyProgress{Method: "copy", Done: 40, Total: 100})
			for silent := range 120 {
				time.Sleep(time.Second)
				got := readStartupStatus(t, path)
				updatedAt, err := time.Parse(time.RFC3339, got["updatedAt"].(string))
				if err != nil {
					t.Fatal(err)
				}
				if age := time.Since(updatedAt); age > 15*time.Second || got["percent"] != float64(40) {
					t.Fatalf("copy %d, silent for %ds: status is %s old with percent %v, want at most 15s and 40", copyNumber+1, silent+1, age, got["percent"])
				}
			}
			s.reportCopy(sqlite.UpdateCopyProgress{Method: "copy", Done: 100, Total: 100, Finished: true})
			time.Sleep(time.Minute)
			requireNoStartupStatus(t, path, "a minute after the copy finished")
		}
	})
}

// On the fake clock the heartbeat and clear wake at the same instant, so every
// round is a real race between the two.
func TestStartupStatusHeartbeatNeverWritesAfterClear(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, path := testStartupStatus(t)
		for range 2000 {
			s.reportCopy(sqlite.UpdateCopyProgress{Method: "copy", Done: 40, Total: 100})
			time.Sleep(startupHeartbeat)
			s.clear()
			requireNoStartupStatus(t, path, "when clear returned")
			synctest.Wait()
			requireNoStartupStatus(t, path, "once the heartbeat had run")
		}
	})
}

func TestStartupStatusRemovesOnlyAnExitedProcessesFile(t *testing.T) {
	if dataDir := os.Getenv("AO_STARTUP_STATUS_COPIER"); dataDir != "" {
		lock, err := datadirlock.Acquire(t.Context(), dataDir, 0)
		if err != nil {
			t.Fatal(err)
		}
		newStartupStatus(os.Getenv("AO_STARTUP_STATUS_RUN_FILE"), nil).reportCopy(sqlite.UpdateCopyProgress{Method: "copy", Done: 40, Total: 100})
		fmt.Println("copying")
		_, _ = io.Copy(io.Discard, os.Stdin) // until killed, or until the parent test is gone
		runtime.KeepAlive(lock)
		os.Exit(0)
	}

	s, path := testStartupStatus(t)
	dataDir := t.TempDir()
	copier := exec.Command(os.Args[0], "-test.run=^TestStartupStatusRemovesOnlyAnExitedProcessesFile$")
	copier.Env = append(os.Environ(), "AO_STARTUP_STATUS_COPIER="+dataDir, "AO_STARTUP_STATUS_RUN_FILE="+filepath.Join(filepath.Dir(path), "running.json"))
	stdout, err := copier.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := copier.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := copier.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = copier.Process.Kill(); _ = copier.Wait() })
	if line, err := bufio.NewReader(stdout).ReadString('\n'); strings.TrimSpace(line) != "copying" {
		t.Fatalf("copier reported %q (%v), want copying", line, err)
	}
	requireCopiersFile := func(when string) {
		t.Helper()
		if got := readStartupStatus(t, path); got["pid"] != float64(copier.Process.Pid) {
			t.Fatalf("status file %s = %v, want the copier's", when, got)
		}
	}

	if _, err := lockDataDir(t.Context(), dataDir, 50*time.Millisecond, slog.New(slog.DiscardHandler)); !errors.Is(err, datadirlock.ErrLocked) {
		t.Fatalf("lock the copier's data dir = %v, want ErrLocked", err)
	}
	otherLock, err := datadirlock.Acquire(t.Context(), t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = otherLock.Release() })
	s.clearLeftover(otherLock)
	requireCopiersFile("after a daemon with another data dir started beside a running copy")

	if err := copier.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = copier.Wait()
	s.clearLeftover(nil)
	requireCopiersFile("after a daemon without a lock started")

	lock, err := lockDataDir(t.Context(), dataDir, 5*time.Second, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Release() })
	s.clearLeftover(lock)
	requireNoStartupStatus(t, path, "once the next daemon held the killed one's data dir")
}

func TestStartupStatusLockWaitStaysFreshUntilItEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, path := testStartupStatus(t)
		s.now = time.Now
		s.reportLockWait()
		for waited := range 400 {
			synctest.Wait() // a heartbeat due at this very second writes first
			got := readStartupStatus(t, path)
			updatedAt, err := time.Parse(time.RFC3339, got["updatedAt"].(string))
			if err != nil {
				t.Fatal(err)
			}
			if _, percent := got["percent"]; got["phase"] != "lock_wait" || percent || time.Since(updatedAt) > 15*time.Second {
				t.Fatalf("status after %ds of waiting = %v", waited, got)
			}
			time.Sleep(time.Second)
		}
		s.clear()
		time.Sleep(time.Minute)
		requireNoStartupStatus(t, path, "a minute after the wait ended")
	})
}

// On the fake clock the waiter's heartbeat and the holder's first report wake at
// the same instant, so every round is a real race between the two.
func TestStartupStatusLockWaitNeverReplacesABackup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		waiter, path := testStartupStatus(t)
		holder := newStartupStatus(filepath.Join(filepath.Dir(path), "running.json"), nil)
		holder.pid = waiter.pid + 1
		t.Cleanup(holder.clear)
		requireBackup := func(when string) {
			t.Helper()
			if got := readStartupStatus(t, path); got["phase"] != "database_backup" || got["percent"] != float64(40) || got["pid"] != float64(holder.pid) {
				t.Fatalf("status %s = %v, want the holder's backup at 40 percent", when, got)
			}
		}
		for range 2000 {
			waiter.reportLockWait()
			time.Sleep(startupHeartbeat)
			holder.reportCopy(sqlite.UpdateCopyProgress{Method: "copy", Done: 40, Total: 100})
			synctest.Wait()
			requireBackup("when the backup starts during the wait")
			if err := waiter.createLockWait([]byte("{}")); err != nil {
				t.Fatal(err)
			}
			requireBackup("when it appears while the waiter creates its file")
			time.Sleep(3 * startupHeartbeat)
			requireBackup("after three more heartbeats of both")

			holder.clear()
			time.Sleep(startupHeartbeat)
			synctest.Wait()
			if got := readStartupStatus(t, path); got["phase"] != "lock_wait" || got["pid"] != float64(waiter.pid) {
				t.Fatalf("status one heartbeat after the backup = %v, want the waiter's", got)
			}

			holder.reportCopy(sqlite.UpdateCopyProgress{Method: "copy", Done: 40, Total: 100})
			waiter.clear()
			requireBackup("after the waiter gave up")
			holder.clear()
			requireNoStartupStatus(t, path, "after both ended")
		}
	})
}

// The app reads the file while the waiter writes it. Linux does not promise that a
// read sees one whole write, so the time may be a mix of two and is not checked.
func TestStartupStatusLockWaitStaysReadableWhileWritten(t *testing.T) {
	s, path := testStartupStatus(t)
	times := [2]time.Time{time.Date(2026, 12, 31, 12, 59, 59, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)}
	writes := 0
	s.now = func() time.Time { writes++; return times[writes%2] }
	s.reportLockWait()

	stop, done := make(chan struct{}), make(chan int)
	go func() {
		reads := 0
		defer func() { done <- reads }()
		for {
			select {
			case <-stop:
				return
			default:
			}
			data, err := os.ReadFile(path)
			var got startupStatusFile
			if err == nil {
				err = json.Unmarshal(data, &got)
			}
			if err != nil || got.Phase != "lock_wait" || got.PID != s.pid {
				t.Errorf("read %q (%v), want a complete status", data, err)
				return
			}
			reads++
		}
	}()
	for range 20000 {
		s.beat()
	}
	close(stop)
	if reads := <-done; reads == 0 {
		t.Fatal("the reader never read")
	}
}
