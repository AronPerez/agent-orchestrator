//go:build !windows

package sessionmanager

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
	"github.com/aoagents/agent-orchestrator/backend/internal/proctree"
)

// startSleeper is a process of this test's own, standing for one a forced end
// could not confirm gone.
func startSleeper(t *testing.T) proctree.Process {
	t.Helper()
	cmd := exec.Command("sleep", "600")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	identities, err := procmem.Identities(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return proctree.Process{PID: cmd.Process.Pid, Start: identities[cmd.Process.Pid].Start}
}

// The list is on disk: after a service restart it is still ended before the
// worker is archived, though the normal stop passes.
func TestArchivingAWorkerEndsWhatAnEarlierTryLeft(t *testing.T) {
	ctx := context.Background()
	lab := workerArchiveLab(t)
	left := startSleeper(t)
	chat := string(lab.first.ID)
	if err := persistenthost.SaveLeftovers(lab.manager.dataDir, chat, []proctree.Process{left}); err != nil {
		t.Fatal(err)
	}
	lab.manager.forceEndChat = (&forcedEnds{results: []error{errors.New("still running")}}).end
	before := lab.record().Activity.State

	if _, err := lab.manager.Kill(ctx, lab.first.ID); !errors.Is(err, ErrWorkerStopUnconfirmed) {
		t.Fatalf("archive = %v, want a refusal while the process runs", err)
	}
	lab.requireWorkerKept(before)

	lab.manager.forceEndChat = persistenthost.ForceEnd
	if _, err := lab.manager.Kill(ctx, lab.first.ID); err != nil {
		t.Fatalf("second archive: %v", err)
	}
	for deadline := time.Now().Add(5 * time.Second); !processalive.Exited(left.PID); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the worker was archived with its process running")
		}
	}
	if persistenthost.HasLeftovers(lab.manager.dataDir, chat) {
		t.Error("the finished list still counts")
	}
}

// The refusal says a restart of the computer helps, also for a list that cannot
// be read.
func TestArchivingAWorkerWithAnUnreadableListWaitsForARestart(t *testing.T) {
	ctx := context.Background()
	lab := workerArchiveLab(t)
	chat := string(lab.first.ID)
	if err := persistenthost.SaveLeftovers(lab.manager.dataDir, chat, []proctree.Process{{PID: 4242, Start: "then"}}); err != nil {
		t.Fatal(err)
	}
	found, err := filepath.Glob(filepath.Join(lab.manager.dataDir, "chat-hosts", chat, "forced-end.*"))
	if err != nil || len(found) != 1 {
		t.Fatalf("lists = %v (%v), want one", found, err)
	}
	if err := os.WriteFile(found[0], []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := lab.record().Activity.State

	if _, err := lab.manager.Kill(ctx, lab.first.ID); !errors.Is(err, ErrWorkerStopUnconfirmed) {
		t.Fatalf("archive = %v, want a refusal", err)
	}
	lab.requireWorkerKept(before)

	// The computer restarted: the list now carries an earlier boot's name.
	if err := os.Rename(found[0], filepath.Join(filepath.Dir(found[0]), "forced-end.0000000000000000.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := lab.manager.Kill(ctx, lab.first.ID); err != nil {
		t.Fatalf("archive after the restart: %v", err)
	}
}
