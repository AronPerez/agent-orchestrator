//go:build darwin || linux

package conpty

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/runtime/conpty/ptyregistry"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// stopLab is a real pty-host whose agent leaves a helper in its process group.
// Neither ends with the terminal.
type stopLab struct {
	rt                  *Runtime
	runFile             string
	handle              ports.RuntimeHandle
	host, agent, helper int
}

func newStopLab(t *testing.T) *stopLab {
	t.Helper()
	dir := t.TempDir()
	l := &stopLab{runFile: filepath.Join(dir, "running.json")}
	t.Cleanup(func() { ptyregistry.SetRunFilePath("") })
	l.restart()
	handle, err := l.rt.Create(context.Background(), ports.RuntimeConfig{
		SessionID: "sess-stop", WorkspacePath: dir,
		Argv: []string{"/bin/sh", "-c", `trap "" HUP; sleep 60 & echo $$ $! > pids.tmp; mv pids.tmp pids; exec sleep 60`},
	})
	if err != nil {
		t.Fatal(err)
	}
	l.handle, l.host = handle, l.rt.sessions["sess-stop"].pid
	t.Cleanup(func() {
		for _, pid := range []int{l.host, l.agent, l.helper} {
			if pid > 0 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	var pids []string
	waitUntil(t, "the agent and its helper", func() bool {
		data, _ := os.ReadFile(filepath.Join(dir, "pids"))
		pids = strings.Fields(string(data))
		return len(pids) == 2
	})
	l.agent, _ = strconv.Atoi(pids[0])
	l.helper, _ = strconv.Atoi(pids[1])
	return l
}

// restart is a new start of the service.
func (l *stopLab) restart() {
	l.rt = New(Options{RunFilePath: l.runFile})
	l.rt.destroyWait = 100 * time.Millisecond
}

func (l *stopLab) signal(t *testing.T, pid int, sig syscall.Signal) {
	t.Helper()
	if err := syscall.Kill(pid, sig); err != nil {
		t.Fatal(err)
	}
	if sig == syscall.SIGKILL {
		waitUntil(t, "a process to end", func() bool { return !pidAlive(pid) })
	}
}

// endAgent ends the leader of the agent's group and returns once its host has
// collected it: until then its number still shows whose the rest of the group is.
func (l *stopLab) endAgent(t *testing.T) {
	t.Helper()
	l.signal(t, l.agent, syscall.SIGKILL)
	waitUntil(t, "the host to collect its agent", func() bool { return errors.Is(syscall.Kill(l.agent, 0), syscall.ESRCH) })
}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func requireNoEntries(t *testing.T) {
	t.Helper()
	if entries, err := ptyregistry.List(context.Background()); err != nil || len(entries) != 0 {
		t.Fatalf("registry = %+v, %v, want it empty", entries, err)
	}
}

// A start that could not be read proves nothing about a process, which an
// ordinary stop never asked for: it goes by the host's number.
func TestOrdinaryStopNeedsNoRecordedStart(t *testing.T) {
	for name, missing := range map[string][]string{
		"host": {"hostStart"}, "agent": {"agentStart"}, "both": {"hostStart", "agentStart"},
	} {
		for state, hung := range map[string]bool{"host runs": false, "host hangs": true} {
			t.Run(name+", "+state, func(t *testing.T) {
				l := newStopLab(t)
				file := filepath.Join(filepath.Dir(l.runFile), "windows-pty-hosts.json")
				data, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				var entries []map[string]any
				if err := json.Unmarshal(data, &entries); err != nil || len(entries) != 1 {
					t.Fatalf("registry = %s, %v", data, err)
				}
				for _, field := range missing {
					delete(entries[0], field)
				}
				if data, err = json.Marshal(entries); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, data, 0o600); err != nil {
					t.Fatal(err)
				}
				l.restart()
				if hung {
					l.signal(t, l.host, syscall.SIGSTOP)
				}
				if err := l.rt.Destroy(context.Background(), l.handle); err != nil || pidAlive(l.host) {
					t.Fatalf("Destroy = %v, host running %t", err, pidAlive(l.host))
				}
				requireNoEntries(t)
			})
		}
	}
}

// An agent that ended before the stop is not left behind by it, whatever it left
// running itself.
func TestOrdinaryStopOfAHungHostWhoseAgentEndedBefore(t *testing.T) {
	l := newStopLab(t)
	l.signal(t, l.host, syscall.SIGSTOP)
	l.signal(t, l.agent, syscall.SIGKILL)
	if err := l.rt.Destroy(context.Background(), l.handle); err != nil || pidAlive(l.host) || !pidAlive(l.helper) {
		t.Fatalf("Destroy = %v, host running %t, helper running %t, want only the helper left", err, pidAlive(l.host), pidAlive(l.helper))
	}
	requireNoEntries(t)
}
