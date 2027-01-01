package sqlite

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/unix"
)

// Going back on a clone runs only on macOS. These use the real clone: the stand-in of other
// systems reads the source file, and closing it would drop the lock these tests look at.

const lockProbeEnv = "AO_TEST_LOCK_PROBE"

// TestHostUpdateLockProbe is lockHeld's child: only another process can ask who holds a lock.
func TestHostUpdateLockProbe(t *testing.T) {
	path := os.Getenv(lockProbeEnv)
	if path == "" {
		return
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	lock := unix.Flock_t{Type: unix.F_WRLCK, Start: 1 << 30, Len: 512}
	if err := unix.FcntlFlock(file.Fd(), unix.F_GETLK, &lock); err != nil {
		t.Fatal(err)
	}
	if lock.Type == unix.F_UNLCK {
		os.Exit(3)
	}
	os.Exit(4)
}

// lockHeld reports whether another process holds SQLite's lock bytes of the file at path.
func lockHeld(t *testing.T, path string) bool {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHostUpdateLockProbe$")
	cmd.Env = append(os.Environ(), lockProbeEnv+"="+path)
	output, _ := cmd.CombinedOutput()
	if code := cmd.ProcessState.ExitCode(); code != 3 && code != 4 {
		t.Fatalf("the lock probe: %v\n%s", cmd.ProcessState, output)
	}
	return cmd.ProcessState.ExitCode() == 4
}

// A POSIX lock goes when its process closes any descriptor of the file. This asks from outside,
// after every step of going back, whether the failed database is still held.
func TestHostUpdateRestoreHoldsTheFailedDatabaseToTheEnd(t *testing.T) {
	for _, left := range []string{"log", "nothing"} {
		t.Run("left="+left, func(t *testing.T) {
			update, _, _ := failedUpdateOnDisk(t, left == "log")
			path := filepath.Join(update.record.DataDir, "ao.db")
			setRestoreClone(t, platformCloneDatabaseFile)
			failed := update.state.Failed[""]
			var asked []string
			restoreStep = func(step string) {
				at := filepath.Join(update.foldDir(), "ao.db") // where the swap parks it
				if file, err := statUpdateCopyFile(path); err == nil && file.sameFile(failed) {
					at = path
				}
				asked = append(asked, step)
				if !lockHeld(t, at) {
					t.Errorf("the lock was gone after %q", step)
				}
			}
			t.Cleanup(func() { restoreStep = func(string) {} })
			if err := update.restoreDatabase(t.Context()); err != nil {
				t.Fatal(err)
			}
			want := []string{"cloned", "folded", "aside -journal", "aside -wal", "aside -shm", "renamed ao.db", "swapped", "recorded", "marked", "unblocked", "exchanged", "restored"}
			if left == "log" { // a step after each rename of a file that is there
				want = slices.Insert(want, 4, "renamed -shm")
				want = slices.Insert(want, 3, "renamed -wal")
			}
			if !slices.Equal(asked, want) {
				t.Errorf("asked after %v", asked)
			}
		})
	}
}

func TestHostUpdateRestoreGivesNoOtherProgramTheDatabaseMeanwhile(t *testing.T) {
	update, failedRows, savedRows := failedUpdateOnDisk(t, true)
	path := filepath.Join(update.record.DataDir, "ao.db")
	setRestoreClone(t, platformCloneDatabaseFile)
	other, _ := openOutsideProgram(t, path)
	if err := other(`PRAGMA busy_timeout`); err != nil { // open, but holding nothing yet
		t.Fatal(err)
	}
	tried := 0
	restoreStep = func(step string) {
		if !slices.Contains([]string{"cloned", "folded", "aside -wal", "swapped"}, step) {
			return
		}
		tried++
		if err := other(`BEGIN IMMEDIATE`); err == nil {
			t.Errorf("another program could write after %q", step)
		} else {
			t.Logf("after %q the other program was told: %v", step, err)
		}
	}
	t.Cleanup(func() { restoreStep = func(string) {} })
	if err := update.restoreDatabase(t.Context()); err != nil {
		t.Fatal(err)
	}
	// It opened the failed database and has read nothing: its write must not reach the restored one.
	err := other(`CREATE TABLE theirs (v TEXT)`)
	t.Logf("after going back the other program was told: %v", err)
	if err == nil {
		t.Error("another program wrote into the restored database")
	}
	if tried != 4 || mustEveryRow(t, path) != savedRows || mustEveryRow(t, update.state.Converted) != failedRows {
		t.Errorf("tried %d times; or a row was lost", tried)
	}
}
