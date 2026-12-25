//go:build !windows

package persistenthost

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
	"github.com/aoagents/agent-orchestrator/backend/internal/proctree"
)

func TestChangedProviderOwnerAfterOrderlyShutdown(t *testing.T) {
	ctx := context.Background()
	cfg := Config{SessionID: "changed-owner", DataDir: t.TempDir(), Workdir: t.TempDir(),
		Env:  append(os.Environ(), "AO_CHAT_HOST_PROVIDER_HELPER=1"),
		Argv: []string{os.Args[0], "-test.run=TestProviderHelper"}, Protocol: ProtocolACP, OwnershipFingerprint: "owner"}
	first, err := ConnectOrStart(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = Shutdown(context.Background(), cfg.DataDir, cfg.SessionID) })
	_ = first.Stdin.Close()
	if err := Shutdown(ctx, cfg.DataDir, cfg.SessionID); err != nil {
		t.Fatal(err)
	}
	cfg.OwnershipFingerprint = "different-owner"
	next, err := ConnectOrStart(ctx, cfg)
	if err != nil {
		t.Fatalf("orderly shutdown blocked changed owner: %v", err)
	}
	t.Cleanup(func() { _ = next.Stdin.Close() })
	d, err := readDescriptor(cfg.DataDir, cfg.SessionID)
	if err != nil || d.OwnershipFingerprint != cfg.OwnershipFingerprint {
		t.Fatalf("replacement descriptor = %+v, %v", d, err)
	}
}

// A forced end that was refused leaves an agent that may still run. Starting the
// chat again then reaches that same agent or is refused: never a second one.
func TestStartingAChatAgainAfterARefusedForcedEndNeverStartsASecondAgent(t *testing.T) {
	endsNothing := proctree.DefaultHooks()
	endsNothing.Kill = func(int) error { return nil }
	endsNothing.Freeze, endsNothing.Resume, endsNothing.Wait = nil, nil, 100*time.Millisecond

	for name, share := range map[string]bool{"its own host": false, "a shared host": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			cfg := Config{
				SessionID: "refused", ShareCodex: share, DataDir: t.TempDir(), Workdir: t.TempDir(),
				Env:  append(os.Environ(), "AO_CHAT_HOST_PROVIDER_HELPER=1"),
				Argv: []string{os.Args[0], "-test.run=TestProviderHelper"},
			}
			first, err := ConnectOrStart(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			d := awaitDescriptor(t, cfg.DataDir, cfg.SessionID)
			t.Cleanup(func() {
				_ = syscall.Kill(-d.ProviderPID, syscall.SIGKILL)
				_ = syscall.Kill(d.PID, syscall.SIGKILL)
			})
			// The refused archive dropped its controller's connection.
			_ = first.Stdin.Close()
			hang(t, d.PID)
			if err := forceEnd(ctx, cfg.DataDir, cfg.SessionID, endsNothing); err == nil {
				t.Fatal("forceEnd passed with the agent still running")
			}

			// While the host is hung nothing can be reached, and nothing starts.
			if _, err := ConnectOrStart(ctx, cfg); !errors.Is(err, ErrOwnershipInconclusive) {
				t.Fatalf("ConnectOrStart on a hung host = %v, want it refused", err)
			}

			// It comes back to life: the same agent is picked up again.
			if err := syscall.Kill(d.PID, syscall.SIGCONT); err != nil {
				t.Fatal(err)
			}
			again, err := ConnectOrStart(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = again.Stdin.Close() })
			if got := requestProviderPID(t, again, 1, "pid"); got != d.ProviderPID {
				t.Fatalf("answered by %d, want the same agent %d", got, d.ProviderPID)
			}
		})
	}
}

// An orchestrator is refused after an ordinary stop, and opening it resumes it
// once. A new agent may only ever follow the old one's end.
func TestStartingAChatAgainAfterARefusedStopNeverRunsTwoAgents(t *testing.T) {
	for name, share := range map[string]bool{"its own host": false, "a shared host": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			cfg := Config{
				SessionID: "refused", ShareCodex: share, DataDir: t.TempDir(), Workdir: t.TempDir(),
				Env:  append(os.Environ(), "AO_CHAT_HOST_PROVIDER_HELPER=1"),
				Argv: []string{os.Args[0], "-test.run=TestProviderHelper"},
			}
			first, err := ConnectOrStart(ctx, cfg)
			if err != nil {
				t.Fatal(err)
			}
			d := awaitDescriptor(t, cfg.DataDir, cfg.SessionID)
			t.Cleanup(func() {
				_ = syscall.Kill(-d.ProviderPID, syscall.SIGKILL)
				_ = syscall.Kill(d.PID, syscall.SIGKILL)
			})
			_ = first.Stdin.Close()
			hang(t, d.PID)
			stopCtx, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			if err := Shutdown(stopCtx, cfg.DataDir, cfg.SessionID); err == nil {
				t.Fatal("Shutdown of a hung host passed")
			}
			if _, err := ConnectOrStart(ctx, cfg); !errors.Is(err, ErrOwnershipInconclusive) {
				t.Fatalf("ConnectOrStart on a hung host = %v, want it refused", err)
			}

			// It comes back and takes the stop it was asked for. Whenever a start
			// succeeds, it is the old agent or the old one is gone.
			if err := syscall.Kill(d.PID, syscall.SIGCONT); err != nil {
				t.Fatal(err)
			}
			var got int
			waitUntil(t, "an agent to answer", func() bool {
				time.Sleep(100 * time.Millisecond)
				again, err := ConnectOrStart(ctx, cfg)
				if err != nil {
					return false
				}
				t.Cleanup(func() { _ = again.Stdin.Close() })
				// A host that is taking the stop hangs up instead of answering.
				got, err = answeringPID(again)
				return err == nil
			})
			if got != d.ProviderPID {
				t.Cleanup(func() { _ = Shutdown(context.Background(), cfg.DataDir, cfg.SessionID) })
				if processalive.Alive(d.ProviderPID) {
					t.Fatalf("agent %d started while %d still runs", got, d.ProviderPID)
				}
			}
			t.Logf("answered by the old agent: %v", got == d.ProviderPID)
		})
	}
}

// answeringPID is requestProviderPID for a host that may hang up instead.
func answeringPID(transport *Transport) (int, error) {
	if _, err := fmt.Fprintln(transport.Stdin, `{"id":1,"method":"pid"}`); err != nil {
		return 0, err
	}
	var response struct {
		Result struct {
			PID int `json:"pid"`
		} `json:"result"`
	}
	if err := json.NewDecoder(transport.Stdout).Decode(&response); err != nil {
		return 0, err
	}
	if response.Result.PID <= 0 {
		return 0, errors.New("the provider did not name itself")
	}
	return response.Result.PID, nil
}

// A forced end can end the host and leave its agent. No new agent starts beside
// it before the computer restarts.
func TestStartingAChatAgainAfterOnlyItsHostWasEndedIsRefused(t *testing.T) {
	cfg, d, agent, _ := startOrphanableHost(t, `echo $$ >"$1"; exec sleep 600`)
	hang(t, d.PID)
	if err := forceEnd(context.Background(), cfg.DataDir, cfg.SessionID, endsAllBut(agent)); err == nil {
		t.Fatal("forceEnd passed with the agent still running")
	}
	waitUntil(t, "host exit", func() bool { return processalive.Exited(d.PID) })
	if !processalive.Alive(agent) {
		t.Fatal("the agent ended, so this shows nothing")
	}
	requireResumeRefused(t, cfg)
}
