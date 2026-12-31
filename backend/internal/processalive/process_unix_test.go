//go:build !windows

package processalive

import (
	"os"
	"os/exec"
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
	if runtime.GOOS == "linux" {
		t.Setenv("PATH", "") // small containers have no ps
	}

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
