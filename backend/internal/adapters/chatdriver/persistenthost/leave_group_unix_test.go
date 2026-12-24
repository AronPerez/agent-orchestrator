//go:build !windows

package persistenthost

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
)

// serviceGroup stands in for this service's process group: it starts at group,
// and leaving moves it to moved. The test process never changes its own.
func serviceGroup(t *testing.T, group, moved int, leaveErr error) (left func() int32) {
	t.Helper()
	read, leave := ownProcessGroup, leaveProcessGroup
	t.Cleanup(func() { ownProcessGroup, leaveProcessGroup = read, leave })
	var current, calls atomic.Int32
	current.Store(int32(group)) //nolint:gosec // Test process numbers.
	ownProcessGroup = func() int { return int(current.Load()) }
	leaveProcessGroup = func() error {
		calls.Add(1)
		if leaveErr == nil {
			current.Store(int32(moved)) //nolint:gosec // Test process numbers.
		}
		return leaveErr
	}
	return calls.Load
}

func TestStopLeavesTheAgentsGroupBeforeItIsSent(t *testing.T) {
	const agent, other = 9000001, 9000002
	for name, tc := range map[string]struct {
		agent, group, moved int
		leaveErr            error
		// leftWhenSent is how often the service had left when the stop request
		// arrived, or -1 for no request at all.
		leftWhenSent int32
	}{
		"in the agent's group":   {agent: agent, group: agent, moved: other, leftWhenSent: 1},
		"in another group":       {agent: agent, group: other, moved: other},
		"cannot leave":           {agent: agent, group: agent, moved: other, leaveErr: errors.New("not permitted"), leftWhenSent: -1},
		"still in it after":      {agent: agent, group: agent, moved: agent, leftWhenSent: -1},
		"no agent and no groups": {},
	} {
		t.Run(name, func(t *testing.T) {
			left := serviceGroup(t, tc.group, tc.moved, tc.leaveErr)
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listener.Close() })
			arrived := make(chan int32, 1)
			go func() {
				sent := int32(-1)
				defer func() { arrived <- sent }()
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				defer func() { _ = conn.Close() }()
				var request hello
				if json.NewDecoder(conn).Decode(&request) != nil || request.Action != "shutdown" {
					return
				}
				sent = left()
				_ = json.NewEncoder(conn).Encode(helloResponse{Error: "refused by the test host"})
			}()
			dataDir := t.TempDir()
			if err := writeDescriptor(dataDir, Descriptor{
				Version: ProtocolVersion, SessionID: "leave", Token: "token",
				Address: listener.Addr().String(), ProviderPID: tc.agent,
			}); err != nil {
				t.Fatal(err)
			}

			err = Shutdown(context.Background(), dataDir, "leave")
			if err == nil {
				t.Fatal("Shutdown passed, want the test host's refusal or none sent")
			}
			if unsent := tc.leftWhenSent == -1; errors.Is(err, ErrOwnershipInconclusive) != unsent {
				t.Fatalf("Shutdown = %v, want an unconfirmed stop %v", err, unsent)
			}
			if got := <-arrived; got != tc.leftWhenSent {
				t.Fatalf("left %d times when the stop arrived, want %d", got, tc.leftWhenSent)
			}
		})
	}
}

func TestStoppingAKilledHostLeavesTheAgentsGroupFirst(t *testing.T) {
	cfg, d, agent, _ := startOrphanableHost(t, `echo $$ >"$1"; exec sleep 600`)
	killHost(t, d.PID)

	serviceGroup(t, agent, agent, nil)
	requireStopRefused(t, cfg)
	if !processalive.Alive(agent) {
		t.Fatal("the agent's group was ended while this service was still in it")
	}

	left := serviceGroup(t, agent, agent+1, nil)
	requireStopPasses(t, cfg, d.PID)
	if !processGroupGone(agent) || left() != 1 {
		t.Fatalf("agent group gone %v after leaving %d times, want gone after once", processGroupGone(agent), left())
	}
}

func TestStoppingASessionOfAKilledSharedHostLeavesTheAgentsGroupFirst(t *testing.T) {
	cfg, agent := startSharedSessions(t)

	serviceGroup(t, agent, agent, nil)
	for _, id := range []string{"first", "second"} {
		if err := Shutdown(context.Background(), cfg.DataDir, id); !errors.Is(err, ErrOwnershipInconclusive) {
			t.Fatalf("stop %s = %v, want it unconfirmed", id, err)
		}
	}
	if !processalive.Alive(agent) {
		t.Fatal("the agent's group was ended while this service was still in it")
	}

	serviceGroup(t, agent, agent+1, nil)
	if err := Shutdown(context.Background(), cfg.DataDir, "first"); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if !processGroupGone(agent) {
		t.Fatalf("agent group %d is still running", agent)
	}
}
