//go:build !windows

package persistenthost

import (
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
)

// Gone is the proof a start needs before it launches another agent, taken
// without dialing the host.
func TestGoneOnlyOnceTheHostAndItsAgentAreProvenGone(t *testing.T) {
	t.Run("nothing was ever started", func(t *testing.T) {
		if !Gone(t.TempDir(), "never") {
			t.Fatal("Gone = false for a chat with no host")
		}
	})

	t.Run("the agent crashes and its host cleans up", func(t *testing.T) {
		cfg, transport, _, agent := startFencedHost(t, "crashed")
		_ = transport.Stdin.Close()
		if Gone(cfg.DataDir, cfg.SessionID) {
			t.Fatal("Gone = true while the host and its agent run")
		}
		if err := syscall.Kill(-agent, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "the crashed chat to read gone", func() bool { return Gone(cfg.DataDir, cfg.SessionID) })
	})

	t.Run("the host is killed and its agent lives", func(t *testing.T) {
		cfg, transport, d, agent := startFencedHost(t, "killed-host")
		_ = transport.Stdin.Close()
		// Stopped first, so it cannot run its cleanup on the way out.
		hang(t, d.PID)
		if err := syscall.Kill(d.PID, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "the host to exit", func() bool { return processalive.Exited(d.PID) })
		if Gone(cfg.DataDir, cfg.SessionID) {
			t.Fatalf("Gone = true with agent %d possibly running", agent)
		}
	})

	t.Run("the host hangs", func(t *testing.T) {
		cfg, transport, d, _ := startFencedHost(t, "hung-host")
		_ = transport.Stdin.Close()
		hang(t, d.PID)
		started := time.Now()
		if Gone(cfg.DataDir, cfg.SessionID) {
			t.Fatal("Gone = true for a hung host")
		}
		// Nothing was dialed: a dial would wait out the handshake.
		if spent := time.Since(started); spent > time.Second {
			t.Fatalf("Gone took %s on a hung host, want no dial", spent)
		}
	})

	t.Run("a chat in a shared host that runs", func(t *testing.T) {
		cfg, _, _, _ := sharedPool(t, "shared-a")
		if Gone(cfg.DataDir, "shared-a") {
			t.Fatal("Gone = true for a chat its shared host still serves")
		}
	})
}
