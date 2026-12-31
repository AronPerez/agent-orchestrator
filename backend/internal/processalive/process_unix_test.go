//go:build !windows

package processalive

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestAliveReportsZombieAsDead(t *testing.T) {
	cmd := exec.Command("sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	defer func() { _ = cmd.Wait() }()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if isZombie(cmd.Process.Pid) {
			if Alive(cmd.Process.Pid) {
				t.Fatal("Alive returned true for zombie process")
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("child did not become a zombie before timeout")
}

func TestAliveFollowsAProcessToItsEnd(t *testing.T) {
	cmd := exec.Command("sh", "-c", "read line")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Wait() })
	if runtime.GOOS == "linux" {
		t.Setenv("PATH", "") // small containers have no ps
	}
	pid := cmd.Process.Pid
	if !Alive(pid) {
		t.Fatal("running: Alive returned false")
	}

	_ = stdin.Close()
	for deadline := time.Now().Add(5 * time.Second); Alive(pid) && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if Alive(pid) || Exited(pid) {
		t.Fatalf("exited but not collected: Alive %t, Exited %t, want both false", Alive(pid), Exited(pid))
	}

	_ = cmd.Wait()
	if Alive(pid) {
		t.Fatal("gone: Alive returned true")
	}
}

func TestAliveIgnoresAStateInTheProgramName(t *testing.T) {
	const comm = "/proc/self/comm"
	name, err := os.ReadFile(comm)
	if err != nil {
		t.Skip("only Linux has the program name next to the state")
	}
	if err := os.WriteFile(comm, []byte("a) Z (b"), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.WriteFile(comm, name, 0) })
	if !Alive(os.Getpid()) {
		t.Fatal("Alive returned false for a running process")
	}

	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	looksRunning := filepath.Join(t.TempDir(), "a) S (b")
	if err := os.Symlink(sh, looksRunning); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(looksRunning, "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Wait() }()
	for deadline := time.Now().Add(5 * time.Second); Alive(cmd.Process.Pid); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("Alive returned true for an exited process")
		}
	}
}

func TestExitedOnlyOnceTheProcessIsReaped(t *testing.T) {
	cmd := exec.Command("sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	pid := cmd.Process.Pid
	deadline := time.Now().Add(5 * time.Second)
	for !isZombie(pid) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	// A zombie still exists for signal 0, as for Node's process.kill(pid, 0).
	if Exited(pid) {
		t.Fatal("Exited returned true for a zombie")
	}
	_ = cmd.Wait()
	if !Exited(pid) {
		t.Fatal("Exited returned false for a reaped process")
	}
	if Exited(0) {
		t.Fatal("Exited returned true for pid 0")
	}
}
