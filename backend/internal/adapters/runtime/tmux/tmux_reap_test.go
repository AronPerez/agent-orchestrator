//go:build !windows

package tmux

import (
	"context"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// TestDestroyReapsSignalTrappingAgent: an agent that ignores SIGHUP and
// SIGTERM survives `tmux kill-session` and the reap's SIGTERM, so Destroy must
// escalate to SIGKILL and leave the pane's process group dead on return —
// including on macOS, where `pkill -s` is unsupported.
func TestDestroyReapsSignalTrappingAgent(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux unavailable")
	}
	ctx := context.Background()
	id := strings.ReplaceAll(t.Name(), "/", "_")
	r := New(Options{Timeout: 5 * time.Second, ReapGrace: 200 * time.Millisecond})
	_ = r.Destroy(ctx, ports.RuntimeHandle{ID: id})
	t.Cleanup(func() { _ = r.Destroy(context.Background(), ports.RuntimeHandle{ID: id}) })

	h, err := r.Create(ctx, ports.RuntimeConfig{
		SessionID:     domain.SessionID(id),
		WorkspacePath: t.TempDir(),
		Argv:          []string{"sh", "-c", "trap '' HUP TERM; while :; do sleep 1; done"},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	pids := r.paneSessionIDs(ctx, id)
	if len(pids) == 0 {
		t.Fatal("no pane pids resolved")
	}

	if err := r.Destroy(ctx, h); err != nil {
		t.Fatalf("Destroy: %v", err)
	}
	// SIGKILL has been sent by the time Destroy returns; allow the killed
	// processes a moment to be reaped (a zombie still answers kill -0).
	for _, pid := range pids {
		deadline := time.Now().Add(time.Second)
		for syscall.Kill(-pid, 0) != syscall.ESRCH {
			if time.Now().After(deadline) {
				t.Fatalf("process group %d still alive 1s after Destroy, want ESRCH", pid)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}
