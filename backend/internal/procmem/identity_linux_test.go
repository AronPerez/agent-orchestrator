//go:build linux

package procmem

import (
	"context"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"
)

// A process that exits while it is read is gone, not unknown. An unknown parent
// makes the process tree untrustworthy, so it is kept for a process that is
// still there and cannot be read.
func TestIdentitiesWithAStatThatCannotBeRead(t *testing.T) {
	// readAfterExit ends and reaps the child between the open and the read.
	readAfterExit := func(t *testing.T, child *exec.Cmd, path string) ([]byte, error) {
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = file.Close() }()
		endChild(child)
		return io.ReadAll(file)
	}
	for name, tc := range map[string]struct {
		read    func(*testing.T, *exec.Cmd, string) ([]byte, error)
		unknown bool
	}{
		"it exits between the open and the read": {read: readAfterExit},
		"the read says there is no such process": {
			read: func(_ *testing.T, _ *exec.Cmd, path string) ([]byte, error) {
				return nil, &fs.PathError{Op: "read", Path: path, Err: syscall.ESRCH}
			},
		},
		"another error, and its folder is gone": {
			read: func(_ *testing.T, child *exec.Cmd, path string) ([]byte, error) {
				endChild(child)
				return nil, &fs.PathError{Op: "read", Path: path, Err: syscall.EIO}
			},
		},
		"another error, and it is still running": {
			read: func(_ *testing.T, _ *exec.Cmd, path string) ([]byte, error) {
				return nil, &fs.PathError{Op: "open", Path: path, Err: syscall.EACCES}
			},
			unknown: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			child := exec.Command("sleep", "60")
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { endChild(child) })
			pid := child.Process.Pid
			target := "/proc/" + strconv.Itoa(pid) + "/stat"
			read := readStat
			t.Cleanup(func() { readStat = read })
			readStat = func(path string) ([]byte, error) {
				if path == target {
					return tc.read(t, child, path)
				}
				return read(path)
			}

			identities, err := Identities(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			identity, listed := identities[pid]
			if listed != tc.unknown || tc.unknown && identity.PPID != UnknownPPID {
				t.Fatalf("listed = %v as %+v, want listed with an unknown parent = %v", listed, identity, tc.unknown)
			}
		})
	}
}

// endChild kills and reaps child, so its /proc entry is gone.
func endChild(child *exec.Cmd) {
	_ = child.Process.Kill()
	_ = child.Wait()
}

// Processes end all the time on a busy computer; none of them may be reported
// as unreadable.
func TestIdentitiesWhileProcessesExit(t *testing.T) {
	done := make(chan struct{})
	var spawners sync.WaitGroup
	for range 4 {
		spawners.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
					_ = exec.Command("true").Run()
				}
			}
		})
	}
	defer spawners.Wait()
	defer close(done)

	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); {
		identities, err := Identities(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for pid, identity := range identities {
			if identity.PPID == UnknownPPID {
				t.Fatalf("process %d is listed with an unknown parent", pid)
			}
		}
	}
}

// Parent and start time come from one /proc read; a command name with spaces
// or parentheses must not shift the fields, and a zombie is not alive.
func TestParseProcStat(t *testing.T) {
	stat := "4242 (a (weird) name) S 17 4242 4242 0 -1 4194560 100 0 0 0 1 2 0 0 20 0 1 0 987654 1000 10 18446744073709551615"
	if id, alive, ok := parseProcStat(stat); !ok || !alive || id.PPID != 17 || id.Start != "987654" {
		t.Fatalf("parse = %+v alive=%v ok=%v; want ppid 17 start 987654", id, alive, ok)
	}
	if _, alive, ok := parseProcStat("4243 (gone) Z 1 4243 4243 0 -1 4194560 0 0 0 0 0 0 0 0 20 0 1 0 987655 0 0 0"); !ok || alive {
		t.Fatal("a zombie is alive")
	}
}
