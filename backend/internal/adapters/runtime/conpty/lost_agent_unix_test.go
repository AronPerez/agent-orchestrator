//go:build darwin || linux

package conpty

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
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

const namelessHostEnv = "AO_TEST_NAMELESS_HOST"

// A pty-host that names no agent when it starts one.
func init() {
	if len(os.Args) > 1 && os.Args[1] == "pty-host" && os.Getenv(namelessHostEnv) != "" {
		os.Exit(RunHost(os.Args[2:], namelessStdout{}))
	}
}

type namelessStdout struct{}

func (namelessStdout) Write(line []byte) (int, error) {
	_, err := os.Stdout.Write(readyRE.ReplaceAll(line, []byte("READY:0 $2")))
	return len(line), err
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

// A stop that killed the host cannot end a group without its leader. Only a
// cancelled move is refused for that: any other stop says so in the log and ends
// the session, unless its request was cancelled.
func TestStopThatCannotTellTheAgentOfAHostItKilled(t *testing.T) {
	type stop = func(context.Context, ports.RuntimeHandle) error
	for name, tc := range map[string]struct {
		stop    func(*Runtime) stop
		cancels bool
		want    error
		logged  int
	}{
		"ordinary stop":     {func(r *Runtime) stop { return r.Destroy }, false, nil, 1},
		"cancelled request": {func(r *Runtime) stop { return r.Destroy }, true, context.Canceled, -1},
		"cancelled move":    {func(r *Runtime) stop { return r.DestroyWithLostAgent }, false, ports.ErrRuntimeProbeInconclusive, 0},
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			l := newStopLab(t)
			l.rt.killHost = func(string) error {
				// A host that hangs just after it ended the group's leader.
				l.endAgent(t)
				l.signal(t, l.host, syscall.SIGSTOP)
				return nil
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancels {
				go func() {
					for deadline := time.Now().Add(10 * time.Second); pidAlive(l.host) && time.Now().Before(deadline); {
						time.Sleep(time.Millisecond)
					}
					cancel()
				}()
			}
			err := tc.stop(l.rt)(ctx, l.handle)
			if !errors.Is(err, tc.want) || pidAlive(l.host) || !pidAlive(l.helper) {
				t.Fatalf("stop = %v, host running %t, helper running %t, want %v and no signal to the helper", err, pidAlive(l.host), pidAlive(l.helper), tc.want)
			}
			if got := logs.String(); tc.logged >= 0 && (strings.Count(got, "\n") != tc.logged || tc.logged == 1 && !strings.Contains(got, strconv.Itoa(l.helper))) {
				t.Fatalf("log = %q, want %d lines that name process %d", got, tc.logged, l.helper)
			}
			if tc.want != nil {
				if entries, err := ptyregistry.List(context.Background()); err != nil || len(entries) != 1 {
					t.Fatalf("registry = %+v, %v, want the entry kept", entries, err)
				}
				if err := l.rt.Destroy(context.Background(), l.handle); err != nil {
					t.Fatalf("the next ordinary stop = %v", err)
				}
			}
			requireNoEntries(t)
		})
	}
}

// A cancelled move answers for what its agent left too, whenever that ended.
func TestCancelOfAHungHostWhoseAgentEndedBefore(t *testing.T) {
	l := newStopLab(t)
	l.endAgent(t)
	l.signal(t, l.host, syscall.SIGSTOP)
	for range 2 {
		if err := l.rt.DestroyWithLostAgent(context.Background(), l.handle); !errors.Is(err, ports.ErrRuntimeProbeInconclusive) || pidAlive(l.host) || !pidAlive(l.helper) {
			t.Fatalf("DestroyWithLostAgent = %v, host running %t, helper running %t, want a refusal that signals nothing", err, pidAlive(l.host), pidAlive(l.helper))
		}
	}
}

// An ended leader that nobody has collected yet keeps its number, which shows that
// the rest of its group is the agent's. This test is the parent of both processes
// and collects neither before the stop has returned.
func TestStopEndsTheGroupOfALeaderNobodyCollected(t *testing.T) {
	for name, lostAgent := range map[string]bool{"ordinary stop": false, "cancelled move": true} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "helper")
			host, agent := startGroup(t, "exec sleep 60"), startGroup(t, `sleep 60 & echo $! > "`+file+`"; exec sleep 60`)
			helper := 0
			waitUntil(t, "the helper", func() bool {
				data, _ := os.ReadFile(file)
				helper, _ = strconv.Atoi(strings.TrimSpace(string(data)))
				return helper != 0
			})
			recordedHost, recorded := agentgroup.Of(host.Process.Pid), agentgroup.Of(agent.Process.Pid)
			rt := registerLost(t, ptyregistry.Entry{PtyHostPID: recordedHost.PID, HostStart: recordedHost.Start, AgentPID: recorded.PID, AgentStart: recorded.Start})
			rt.destroyWait = 100 * time.Millisecond
			rt.killHost = func(string) error {
				// A host that hangs just after it ended the group's leader.
				err := syscall.Kill(recorded.PID, syscall.SIGKILL)
				waitUntil(t, "the leader to end", func() bool { return !pidAlive(recorded.PID) })
				return err
			}
			if err := rt.destroy(context.Background(), lostHandle, lostAgent); err != nil || pidAlive(recordedHost.PID) || pidAlive(helper) {
				t.Fatalf("destroy = %v, host running %t, helper running %t, want all of them ended", err, pidAlive(recordedHost.PID), pidAlive(helper))
			}
			requireNoEntries(t)
		})
	}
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
				for _, pid := range []int{sess.pid, sess.agent.PID} {
					if pid > 0 { // 0 is this test's own process group.
						_ = syscall.Kill(pid, syscall.SIGKILL)
					}
				}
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

// The host's own stop can end the group's leader before the host is lost. Nobody
// can tell then whose the rest is.
func TestCancelWhoseHostDiesAfterTheLeaderOfAGroupThatStillRuns(t *testing.T) {
	for name, endedBefore := range map[string]bool{"leader ends during the cancel": false, "leader had ended before": true} {
		t.Run(name, func(t *testing.T) {
			l := newStopLab(t)
			l.rt.destroyWait = 5 * time.Second
			if endedBefore {
				l.endAgent(t)
			}
			l.rt.killHost = func(string) error {
				if !endedBefore {
					l.endAgent(t)
				}
				return syscall.Kill(l.host, syscall.SIGKILL)
			}
			err := l.rt.DestroyWithLostAgent(context.Background(), l.handle)
			if !errors.Is(err, ports.ErrRuntimeProbeInconclusive) || !pidAlive(l.helper) {
				t.Fatalf("DestroyWithLostAgent = %v, helper running %t, want a refusal that signals nothing", err, pidAlive(l.helper))
			}
		})
	}
}

// Once its own child has ended, the macOS host ends nobody. The Linux host goes by
// the session, and ends what is left of it.
func TestCancelOfAHealthyHostWhoseAgentEndedBefore(t *testing.T) {
	l := newStopLab(t)
	l.rt.destroyWait = 5 * time.Second
	ctx := context.Background()
	l.signal(t, l.agent, syscall.SIGKILL)
	waitUntil(t, "the host to notice", func() bool {
		alive, err := l.rt.IsChildAlive(ctx, l.handle)
		return err == nil && !alive
	})
	err := l.rt.DestroyWithLostAgent(ctx, l.handle)
	if runtime.GOOS == "darwin" {
		entries, listErr := ptyregistry.List(ctx)
		if !errors.Is(err, ports.ErrRuntimeProbeInconclusive) || !pidAlive(l.helper) || listErr != nil || len(entries) != 1 {
			t.Fatalf("DestroyWithLostAgent = %v, helper running %t, registry = %+v, %v, want a refusal that keeps the entry", err, pidAlive(l.helper), entries, listErr)
		}
		l.signal(t, l.helper, syscall.SIGKILL)
		err = l.rt.DestroyWithLostAgent(ctx, l.handle)
	}
	if err != nil || pidAlive(l.host) || pidAlive(l.helper) {
		t.Fatalf("DestroyWithLostAgent = %v, host running %t, helper running %t", err, pidAlive(l.host), pidAlive(l.helper))
	}
	requireNoEntries(t)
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

// A host that hangs right after its start has named its agent by then.
func TestCreateRecordsTheAgentOfAHostThatHangs(t *testing.T) {
	t.Cleanup(func() { ptyregistry.SetRunFilePath("") })
	dir := t.TempDir()
	rt := New(Options{RunFilePath: filepath.Join(dir, "running.json")})
	rt.destroyWait = 100 * time.Millisecond
	rt.spawner = func(ctx context.Context, id, cwd string, argv []string, env map[string]string, opts HostOptions) (string, int, error) {
		addr, pid, err := defaultSpawnHost(ctx, id, cwd, argv, env, opts)
		if err == nil {
			err = syscall.Kill(pid, syscall.SIGSTOP)
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
		}
		return addr, pid, err
	}
	ctx := context.Background()
	handle, err := rt.Create(ctx, ports.RuntimeConfig{SessionID: "sess-hangs", WorkspacePath: dir,
		Argv: []string{"/bin/sh", "-c", `trap "" HUP; echo $$ > pid.tmp; mv pid.tmp pid; exec sleep 60`}})
	if err != nil {
		t.Fatal(err)
	}
	agent := startedAgent(t, dir)
	entries, err := ptyregistry.List(ctx)
	if err != nil || len(entries) != 1 || entries[0].AgentPID != agent || entries[0].AgentStart == "" || entries[0].HostStart == "" {
		t.Errorf("registry = %+v, %v, want agent %d recorded", entries, err, agent)
	}
	if err := rt.DestroyWithLostAgent(ctx, handle); err != nil || pidAlive(agent) {
		t.Errorf("DestroyWithLostAgent = %v, agent running %t, want it ended", err, pidAlive(agent))
	}
}

// Without the agent's number a later stop could not tell whether it still runs.
func TestCreateFailsWhenTheHostNamesNoAgent(t *testing.T) {
	t.Cleanup(func() { ptyregistry.SetRunFilePath("") })
	dir := t.TempDir()
	rt := New(Options{RunFilePath: filepath.Join(dir, "running.json")})
	ctx := context.Background()
	handle, err := rt.Create(ctx, ports.RuntimeConfig{SessionID: "sess-nameless", WorkspacePath: dir, Env: map[string]string{namelessHostEnv: "1"},
		Argv: []string{"/bin/sh", "-c", `echo $$ > pid.tmp; mv pid.tmp pid; exec sleep 60`}})
	if err == nil {
		agent := startedAgent(t, dir)
		t.Errorf("Create = %v, want a failed start; agent %d runs", handle, agent)
		if err := rt.Destroy(ctx, ports.RuntimeHandle{ID: "sess-nameless"}); err != nil {
			t.Fatal(err)
		}
	}
	if data, err := os.ReadFile(filepath.Join(dir, "pid")); err == nil {
		if agent, _ := strconv.Atoi(strings.TrimSpace(string(data))); pidAlive(agent) {
			t.Errorf("agent %d still runs", agent)
		}
	}
	requireNoEntries(t)
}

func startedAgent(t *testing.T, dir string) (agent int) {
	t.Helper()
	waitUntil(t, "the agent to start", func() bool {
		data, _ := os.ReadFile(filepath.Join(dir, "pid"))
		agent, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		return agent > 0
	})
	t.Cleanup(func() { _ = syscall.Kill(agent, syscall.SIGKILL) })
	return agent
}
