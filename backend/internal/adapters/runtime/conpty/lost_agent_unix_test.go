//go:build darwin || linux

package conpty

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/runtime/conpty/agentgroup"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/runtime/conpty/ptyregistry"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

var lostHandle = ports.RuntimeHandle{ID: "sess-lost"}

func waitUntil(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// startGroup runs script as the leader of a process group of its own.
func startGroup(t *testing.T, script string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() })
	return cmd
}

// registerLost records entry for a service that has just started. Its address is
// another host's by now, which nothing may be sent to.
func registerLost(t *testing.T, entry ptyregistry.Entry) *Runtime {
	t.Helper()
	other, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	go func() {
		if conn, err := other.Accept(); err == nil {
			_ = conn.Close()
			t.Error("the lost host's address was contacted")
		}
	}()
	t.Cleanup(func() { ptyregistry.SetRunFilePath("") })
	rt := New(Options{RunFilePath: filepath.Join(t.TempDir(), "running.json")})
	entry.SessionID, entry.PipePath, entry.LaunchID = lostHandle.ID, other.Addr().String(), "launch-1"
	if err := ptyregistry.Register(context.Background(), entry); err != nil {
		t.Fatal(err)
	}
	return rt
}

func requireNoEntries(t *testing.T) {
	t.Helper()
	if entries, err := ptyregistry.List(context.Background()); err != nil || len(entries) != 0 {
		t.Fatalf("registry = %+v, %v, want it empty", entries, err)
	}
}

func TestNoOtherProgramWithARecordedNumberIsSignalled(t *testing.T) {
	gone := deadPID()
	for _, tc := range []struct {
		name string
		// entry names other, whose start record is "<boot> <start>".
		entry  func(other int, boot, start string) ptyregistry.Entry
		refuse bool
	}{
		{"host's number in use again", func(other int, boot, _ string) ptyregistry.Entry {
			return ptyregistry.Entry{PtyHostPID: other, HostStart: boot + " 1", AgentPID: gone, AgentStart: boot + " 1"}
		}, false},
		{"agent's number in use again", func(other int, boot, _ string) ptyregistry.Entry {
			return ptyregistry.Entry{PtyHostPID: gone, HostStart: boot + " 1", AgentPID: other, AgentStart: boot + " 1"}
		}, false},
		{"computer restarted, host's number and start in use again", func(other int, boot, start string) ptyregistry.Entry {
			return ptyregistry.Entry{PtyHostPID: other, HostStart: earlier(boot) + start, AgentPID: gone, AgentStart: earlier(boot) + start}
		}, false},
		{"computer restarted, agent's number and start in use again", func(other int, boot, start string) ptyregistry.Entry {
			return ptyregistry.Entry{PtyHostPID: gone, HostStart: earlier(boot) + start, AgentPID: other, AgentStart: earlier(boot) + start}
		}, false},
		{"computer restarted, numbers unused", func(_ int, boot, start string) ptyregistry.Entry {
			return ptyregistry.Entry{PtyHostPID: gone, HostStart: earlier(boot) + start, AgentPID: gone, AgentStart: earlier(boot) + start}
		}, false},
		{"host's start was not readable", func(other int, boot, _ string) ptyregistry.Entry {
			return ptyregistry.Entry{PtyHostPID: other, AgentPID: gone, AgentStart: boot + " 1"}
		}, true},
		{"agent's start was not readable", func(other int, boot, _ string) ptyregistry.Entry {
			return ptyregistry.Entry{PtyHostPID: gone, HostStart: boot + " 1", AgentPID: other}
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			other := startGroup(t, "exec sleep 60")
			pid := other.Process.Pid
			boot, start, ok := strings.Cut(persistenthost.StartRecord(pid), " ")
			if !ok {
				t.Fatal("cannot read a process start")
			}
			rt := registerLost(t, tc.entry(pid, boot, start))
			err := rt.DestroyWithLostAgent(context.Background(), lostHandle)
			if !pidAlive(pid) {
				t.Fatal("another program was ended")
			}
			if tc.refuse {
				if !errors.Is(err, ports.ErrRuntimeProbeInconclusive) || !strings.Contains(err.Error(), strconv.Itoa(pid)) {
					t.Fatalf("DestroyWithLostAgent = %v, want a refusal that names process %d", err, pid)
				}
				_ = other.Process.Kill()
				_ = other.Wait()
				err = rt.DestroyWithLostAgent(context.Background(), lostHandle)
			}
			if err != nil {
				t.Fatalf("DestroyWithLostAgent = %v", err)
			}
			requireNoEntries(t)
		})
	}
}

// earlier is another boot id of boot's kind, and the space after it.
func earlier(boot string) string {
	source, _, _ := strings.Cut(boot, ":")
	return source + ":earlier "
}

// Without its leader nothing shows whose group it is.
func TestLostGroupWithoutItsLeaderIsRefusedUntilItEnds(t *testing.T) {
	file := filepath.Join(t.TempDir(), "helper")
	agent := startGroup(t, `sleep 60 & echo $! > "`+file+`"; read -r x`)
	recorded := agentgroup.Of(agent.Process.Pid)
	helper := 0
	waitUntil(t, "the helper", func() bool {
		data, _ := os.ReadFile(file)
		helper, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		return helper != 0
	})
	_ = agent.Wait() // No input: it ends at once.

	// An agent of an earlier boot is gone, whoever has its number now.
	boot, start, _ := strings.Cut(recorded.Start, " ")
	rt := registerLost(t, ptyregistry.Entry{PtyHostPID: deadPID(), HostStart: earlier(boot) + start, AgentPID: recorded.PID, AgentStart: earlier(boot) + start})
	if err := rt.DestroyWithLostAgent(context.Background(), lostHandle); err != nil || !pidAlive(helper) {
		t.Fatalf("DestroyWithLostAgent after a restart of the computer = %v, helper running %t", err, pidAlive(helper))
	}
	requireNoEntries(t)

	rt = registerLost(t, ptyregistry.Entry{PtyHostPID: deadPID(), HostStart: recorded.Start, AgentPID: recorded.PID, AgentStart: recorded.Start})
	for range 2 {
		err := rt.DestroyWithLostAgent(context.Background(), lostHandle)
		if !errors.Is(err, ports.ErrRuntimeProbeInconclusive) || !strings.Contains(err.Error(), strconv.Itoa(helper)) || !pidAlive(helper) {
			t.Fatalf("DestroyWithLostAgent = %v, helper running %t, want a refusal that names process %d and signals nothing", err, pidAlive(helper), helper)
		}
	}
	if err := syscall.Kill(helper, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the helper to end", func() bool { return !pidAlive(helper) })
	if err := rt.DestroyWithLostAgent(context.Background(), lostHandle); err != nil {
		t.Fatalf("DestroyWithLostAgent after the helper ended = %v", err)
	}
	requireNoEntries(t)
}

// Nothing collects an exited agent in a container without an init process.
func TestLostAgentThatExitedCountsAsGone(t *testing.T) {
	agent := startGroup(t, "exec sleep 60")
	recorded := agentgroup.Of(agent.Process.Pid)
	_ = agent.Process.Kill()
	waitUntil(t, "the agent to exit", func() bool { return !pidAlive(recorded.PID) })
	rt := registerLost(t, ptyregistry.Entry{PtyHostPID: deadPID(), HostStart: recorded.Start, AgentPID: recorded.PID, AgentStart: recorded.Start})
	if err := rt.DestroyWithLostAgent(context.Background(), lostHandle); err != nil {
		t.Fatalf("DestroyWithLostAgent = %v", err)
	}
	requireNoEntries(t)
}

func TestEntryEndsWhenAnotherProgramHasItsHostsNumber(t *testing.T) {
	other := agentgroup.Of(startGroup(t, "exec sleep 60").Process.Pid)
	boot, _, _ := strings.Cut(other.Start, " ")
	registerLost(t, ptyregistry.Entry{PtyHostPID: other.PID, HostStart: boot + " 1", AgentPID: deadPID(), AgentStart: boot + " 1"})
	requireNoEntries(t)
}

// Entries of an older version name no agent, so they go with their host.
func TestEntryWithoutAnAgentEndsWithItsHost(t *testing.T) {
	rt := registerLost(t, ptyregistry.Entry{PtyHostPID: deadPID()})
	requireNoEntries(t)
	if err := rt.Destroy(context.Background(), lostHandle); err != nil {
		t.Fatalf("Destroy = %v", err)
	}
}

// A line kept for a cancelled move must not bring the session back for anybody
// else, as its host is gone.
func TestLostHostIsAbsentForEverybodyElse(t *testing.T) {
	ctx := context.Background()
	agent := startGroup(t, "exec sleep 60").Process.Pid
	start := persistenthost.StartRecord(agent)
	rt := registerLost(t, ptyregistry.Entry{PtyHostPID: deadPID(), HostStart: start, AgentPID: agent, AgentStart: start})
	ref := func(h ports.RuntimeHandle) ports.SupervisedProcessRef {
		return ports.SupervisedProcessRef{SessionID: domain.SessionID(h.ID), LaunchID: "launch-1"}
	}
	for name, call := range map[string]func(ports.RuntimeHandle) (any, error){
		"IsAlive":      func(h ports.RuntimeHandle) (any, error) { return rt.IsAlive(ctx, h) },
		"IsChildAlive": func(h ports.RuntimeHandle) (any, error) { return rt.IsChildAlive(ctx, h) },
		"ProbeFencedRuntime": func(h ports.RuntimeHandle) (any, error) {
			return rt.ProbeFencedRuntime(ctx, ports.FencedRuntimeRef{SessionID: domain.SessionID(h.ID), Handle: h, Generation: "launch-1"}), nil
		},
		"IsSupervisedProcessAlive":   func(h ports.RuntimeHandle) (any, error) { return rt.IsSupervisedProcessAlive(ctx, h, ref(h)) },
		"ProcessRootPIDs":            func(h ports.RuntimeHandle) (any, error) { return rt.ProcessRootPIDs(ctx, h) },
		"BoundedProcessRoots":        func(h ports.RuntimeHandle) (any, error) { return rt.BoundedProcessRoots(ctx, h) },
		"HasSupervisedProcessRecord": func(h ports.RuntimeHandle) (any, error) { return rt.HasSupervisedProcessRecord(ctx, h) },
		"RunningWorkloadCommands":    func(h ports.RuntimeHandle) (any, error) { return rt.RunningWorkloadCommands(ctx, h, ref(h)) },
		"SendMessage":                func(h ports.RuntimeHandle) (any, error) { return nil, rt.SendMessage(ctx, h, "hello") },
		"SendInput":                  func(h ports.RuntimeHandle) (any, error) { return nil, rt.SendInput(ctx, h, "x") },
		"Interrupt":                  func(h ports.RuntimeHandle) (any, error) { return nil, rt.Interrupt(ctx, h) },
		"GetOutput":                  func(h ports.RuntimeHandle) (any, error) { return rt.GetOutput(ctx, h, 1) },
		"GetStyledOutput":            func(h ports.RuntimeHandle) (any, error) { return rt.GetStyledOutput(ctx, h, 1) },
		"Attach":                     func(h ports.RuntimeHandle) (any, error) { return rt.Attach(ctx, h, 24, 80) },
		"TerminalReplay":             func(h ports.RuntimeHandle) (any, error) { return rt.TerminalReplay(ctx, h) },
		"WatchTerminalForeground": func(h ports.RuntimeHandle) (any, error) {
			return nil, rt.WatchTerminalForeground(ctx, h, func(ports.TerminalForeground) {})
		},
	} {
		got, gotErr := call(lostHandle)
		want, wantErr := call(ports.RuntimeHandle{ID: "sess-none"})
		if !reflect.DeepEqual(got, want) || strings.ReplaceAll(fmt.Sprint(gotErr), lostHandle.ID, "sess-none") != fmt.Sprint(wantErr) {
			t.Errorf("%s = %v, %v, want %v, %v as for an unknown session", name, got, gotErr, want, wantErr)
		}
	}
	if entries, err := ptyregistry.List(ctx); err != nil || len(entries) != 1 || !pidAlive(agent) {
		t.Fatalf("registry = %+v, %v, agent running %t, want the line kept for a cancelled move", entries, err, pidAlive(agent))
	}
	if err := rt.Destroy(ctx, lostHandle); err != nil || !pidAlive(agent) {
		t.Fatalf("Destroy = %v, agent running %t, want it untouched", err, pidAlive(agent))
	}
	requireNoEntries(t)
}

// A stop that killed the host has left its agent without one, so it answers for
// the agent until that is proven gone.
func TestStopThatKilledTheHostKeepsAnsweringForItsAgent(t *testing.T) {
	file := filepath.Join(t.TempDir(), "helper")
	t.Cleanup(func() { ptyregistry.SetRunFilePath("") })
	rt := New(Options{RunFilePath: filepath.Join(t.TempDir(), "running.json")})
	rt.destroyWait = 50 * time.Millisecond
	ctx := context.Background()
	handle, err := rt.Create(ctx, ports.RuntimeConfig{
		SessionID: "sess-hung", WorkspacePath: t.TempDir(),
		Argv: []string{"/bin/sh", "-c", `trap "" HUP; sleep 60 & echo $! > "` + file + `"; exec sleep 60`},
	})
	if err != nil {
		t.Fatal(err)
	}
	sess := rt.sessions["sess-hung"]
	helper := 0
	t.Cleanup(func() {
		_ = syscall.Kill(sess.pid, syscall.SIGKILL)
		_ = syscall.Kill(sess.agent.PID, syscall.SIGKILL)
		if helper > 0 {
			_ = syscall.Kill(helper, syscall.SIGKILL)
		}
	})
	waitUntil(t, "the helper", func() bool {
		data, _ := os.ReadFile(file)
		helper, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		return helper != 0
	})
	// A host that hangs just after it ended the group's leader.
	if err := syscall.Kill(sess.pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(sess.agent.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := rt.Destroy(ctx, handle); !errors.Is(err, ports.ErrRuntimeProbeInconclusive) || !pidAlive(helper) {
			t.Fatalf("Destroy = %v, helper running %t, want a refusal that signals nothing", err, pidAlive(helper))
		}
	}
	if pidAlive(sess.pid) {
		t.Fatal("the hung host was not ended")
	}
	_ = syscall.Kill(helper, syscall.SIGKILL)
	waitUntil(t, "the helper to end", func() bool { return !pidAlive(helper) })
	if err := rt.Destroy(ctx, handle); err != nil {
		t.Fatalf("Destroy after the helper ended = %v", err)
	}
	requireNoEntries(t)
}

// A host can die of something else while a stop waits for it.
func TestHostThatDiesDuringTheStop(t *testing.T) {
	for name, lostAgent := range map[string]bool{"cancelled move ends its agent": true, "any other stop leaves it": false} {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(func() { ptyregistry.SetRunFilePath("") })
			rt := New(Options{RunFilePath: filepath.Join(t.TempDir(), "running.json")})
			ctx := context.Background()
			handle, err := rt.Create(ctx, ports.RuntimeConfig{
				SessionID: "sess-dies", WorkspacePath: t.TempDir(), Argv: []string{"/bin/sh", "-c", `trap "" HUP; exec sleep 60`},
			})
			if err != nil {
				t.Fatal(err)
			}
			sess := rt.sessions["sess-dies"]
			t.Cleanup(func() {
				_ = syscall.Kill(sess.pid, syscall.SIGKILL)
				_ = syscall.Kill(sess.agent.PID, syscall.SIGKILL)
			})
			time.Sleep(100 * time.Millisecond) // The shell sets its trap.
			rt.killHost = func(string) error { return syscall.Kill(sess.pid, syscall.SIGKILL) }
			if err := rt.destroy(ctx, handle, lostAgent); err != nil || pidAlive(sess.agent.PID) == lostAgent {
				t.Fatalf("destroy = %v, agent running %t", err, pidAlive(sess.agent.PID))
			}
			requireNoEntries(t)
		})
	}
}

// What an agent leaves running is not the agent: its host answers for the stop.
func TestDestroyAfterTheAgentEndedAndLeftAHelper(t *testing.T) {
	file := filepath.Join(t.TempDir(), "helper")
	t.Cleanup(func() { ptyregistry.SetRunFilePath("") })
	rt := New(Options{RunFilePath: filepath.Join(t.TempDir(), "running.json")})
	ctx := context.Background()
	handle, err := rt.Create(ctx, ports.RuntimeConfig{
		SessionID: "sess-helper", WorkspacePath: t.TempDir(),
		Argv: []string{"/bin/sh", "-c", `trap "" HUP; sleep 60 & echo $! > "` + file + `"`},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if data, err := os.ReadFile(file); err == nil {
			if helper, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				_ = syscall.Kill(helper, syscall.SIGKILL)
			}
		}
	})
	waitUntil(t, "the agent to end", func() bool {
		alive, err := rt.IsChildAlive(ctx, handle)
		return err == nil && !alive
	})
	if err := rt.Destroy(ctx, handle); err != nil {
		t.Fatalf("Destroy = %v", err)
	}
	requireNoEntries(t)
}

// A shell tab starts its shell when someone looks at it, after it was recorded.
func TestCreateRecordsNoAgentBeforeItStarts(t *testing.T) {
	for name, onAttach := range map[string]bool{"agent": false, "shell tab": true} {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(func() { ptyregistry.SetRunFilePath("") })
			rt := New(Options{RunFilePath: filepath.Join(t.TempDir(), "running.json")})
			ctx := context.Background()
			handle, err := rt.Create(ctx, ports.RuntimeConfig{SessionID: "sess-tab", WorkspacePath: t.TempDir(), Argv: []string{"/bin/sh"}, StartOnAttach: onAttach})
			if err != nil {
				t.Fatal(err)
			}
			entries, err := ptyregistry.List(ctx)
			if err != nil || len(entries) != 1 {
				t.Fatalf("registry = %+v, %v", entries, err)
			}
			e := entries[0]
			if recorded := e.AgentPID > 0 && e.AgentStart != "" && e.HostStart != ""; recorded == onAttach {
				t.Errorf("recorded agent %d started %q, host started %q", e.AgentPID, e.AgentStart, e.HostStart)
			}
			if err := rt.Destroy(ctx, handle); err != nil {
				t.Fatal(err)
			}
		})
	}
}
