//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/runtime/conpty"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
)

const (
	savingAgentEnv  = "AO_TEST_SAVING_AGENT"
	leavingAgentEnv = "AO_TEST_LEAVING_AGENT"
)

// Started by a terminal session, this binary is the real terminal host or the
// real supervisor, or an agent that needs time to save when it is told to end, or
// one that leaves its supervisor's process group.
func init() {
	if len(os.Args) < 2 {
		return
	}
	switch os.Args[1] {
	case "pty-host", "agent-process":
		if err := Execute(); err != nil {
			PrintError(os.Stderr, err)
			os.Exit(ExitCode(err))
		}
		os.Exit(0)
	case savingAgentEnv:
		told := make(chan os.Signal, 8)
		signal.Notify(told, syscall.SIGHUP, syscall.SIGTERM)
		agentStarted()
		<-told
		time.Sleep(100 * time.Millisecond)
		_ = os.WriteFile(os.Getenv("F")+".saved", nil, 0o600)
		os.Exit(0)
	case leavingAgentEnv:
		var err error
		if os.Args[2] == "session" {
			_, err = syscall.Setsid()
		} else {
			err = syscall.Setpgid(0, 0)
		}
		if err == nil && os.Args[2] == "foreground" {
			signal.Ignore(syscall.SIGTTOU)
			err = unix.IoctlSetPointerInt(0, unix.TIOCSPGRP, os.Getpid())
			signal.Reset(syscall.SIGTTOU)
		}
		if err != nil {
			os.Exit(1)
		}
		agentStarted()
		time.Sleep(time.Minute)
		os.Exit(0)
	}
}

func agentStarted() {
	f := os.Getenv("F")
	_ = os.WriteFile(f+".tmp", []byte(strconv.Itoa(os.Getpid())), 0o600)
	_ = os.Rename(f+".tmp", f)
}

const (
	agentRuns       = `echo $$ > "$F.tmp"; mv "$F.tmp" "$F"; exec sleep 60`
	stubbornAgent   = `trap "" HUP TERM; ` + agentRuns
	terminatedAgent = `trap "" HUP; ` + agentRuns
	crashingAgent   = `echo $$ > "$F.tmp"; mv "$F.tmp" "$F"; n=0; while [ ! -e "$F.crash" ] && [ $n -lt 3000 ]; do sleep 0.02; n=$((n+1)); done; exit 3`
	// Its command stays in its process group and is never told by the agent.
	agentWithCommand = `sleep 60 & echo $! > "$F.command"; echo $$ > "$F.tmp"; mv "$F.tmp" "$F"; wait`
)

type supervisedAgent struct {
	rt                      *conpty.Runtime
	cfg                     ports.RuntimeConfig
	handle                  ports.RuntimeHandle
	file                    string
	host, supervisor, agent int
	// failed counts the agent's reported deaths, reports everything reported.
	failed, reports *atomic.Int32
}

func startSupervisedAgent(t *testing.T, agentArgv ...string) supervisedAgent {
	t.Helper()
	dir := t.TempDir()
	s := supervisedAgent{file: filepath.Join(dir, "agent"), failed: new(atomic.Int32), reports: new(atomic.Int32)}
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if bytes.Contains(body, []byte(`"process-failed"`)) {
			s.failed.Add(1)
		}
		s.reports.Add(1)
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(daemon.Close)
	runFile := filepath.Join(dir, "running.json")
	writeRunFileFor(t, testConfig{runFile: runFile}, daemon)
	s.rt = conpty.New(conpty.Options{RunFilePath: runFile})
	t.Cleanup(func() { conpty.New(conpty.Options{}) })
	s.cfg = ports.RuntimeConfig{
		SessionID: "ao-7", WorkspacePath: dir,
		Argv: append([]string{os.Args[0], "agent-process", "supervise", "--session", "ao-7", "--launch", "launch-3", "--"}, agentArgv...),
		Env:  map[string]string{"F": s.file, "AO_RUN_FILE": runFile, "AO_DATA_DIR": dir},
	}
	var err error
	if s.handle, err = s.rt.Create(context.Background(), s.cfg); err != nil {
		t.Fatal(err)
	}
	roots, err := s.rt.ProcessRootPIDs(context.Background(), s.handle)
	if err != nil || len(roots) != 1 {
		t.Fatalf("terminal host = %v, %v", roots, err)
	}
	s.host = roots[0]
	t.Cleanup(func() { _ = syscall.Kill(s.host, syscall.SIGKILL) })
	waitFor(t, "the agent to start", func() bool { s.agent = readPID(s.file); return s.agent != 0 })
	t.Cleanup(func() { _ = syscall.Kill(s.agent, syscall.SIGKILL) })
	children, err := exec.Command("pgrep", "-P", strconv.Itoa(s.host)).Output()
	if err != nil {
		t.Fatalf("find the supervisor: %v", err)
	}
	if s.supervisor, err = strconv.Atoi(strings.TrimSpace(string(children))); err != nil || s.supervisor == s.agent {
		t.Fatalf("the host's child is %q, want the supervisor", children)
	}
	t.Cleanup(func() { _ = syscall.Kill(-s.supervisor, syscall.SIGKILL) })
	return s
}

func (s supervisedAgent) restart() *conpty.Runtime {
	return conpty.New(conpty.Options{RunFilePath: s.cfg.Env["AO_RUN_FILE"]})
}

func (s supervisedAgent) requireEnded(t *testing.T, err error) {
	t.Helper()
	if err != nil || processalive.Alive(s.agent) || processalive.Alive(s.supervisor) {
		t.Fatalf("stop = %v, agent running %t, supervisor running %t", err, processalive.Alive(s.agent), processalive.Alive(s.supervisor))
	}
}

func (s supervisedAgent) killHost(t *testing.T) {
	t.Helper()
	if err := syscall.Kill(s.host, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the host to go", func() bool { return !processalive.Alive(s.host) })
}

func readPID(path string) int {
	data, _ := os.ReadFile(path)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return pid
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// The agent does not read its terminal, so only a hangup tells it.
func TestAgentAndItsCommandEndWithAKilledHost(t *testing.T) {
	for name, script := range map[string]string{"agent alone": agentRuns, "its command still runs": agentWithCommand} {
		t.Run(name, func(t *testing.T) {
			s := startSupervisedAgent(t, "/bin/sh", "-c", script)
			s.killHost(t)
			waitFor(t, "the agent to end", func() bool { return !processalive.Alive(s.agent) })
			waitFor(t, "its supervisor to end", func() bool { return !processalive.Alive(s.supervisor) })
			if command := readPID(s.file + ".command"); command != 0 {
				waitFor(t, "its command to end", func() bool { return !processalive.Alive(command) })
			}
		})
	}
}

func TestCancelledMoveEndsAnAgentThatOutlivedItsHost(t *testing.T) {
	for name, restarted := range map[string]bool{"same service": false, "restarted service": true} {
		t.Run(name, func(t *testing.T) {
			s := startSupervisedAgent(t, "/bin/sh", "-c", stubbornAgent)
			leader := persistenthost.StartRecord(s.supervisor)
			s.killHost(t)
			time.Sleep(200 * time.Millisecond)
			if !processalive.Alive(s.agent) || leader == "" || persistenthost.StartRecord(s.supervisor) != leader {
				t.Fatalf("agent running %t, its group's leader is %q, want %q", processalive.Alive(s.agent), persistenthost.StartRecord(s.supervisor), leader)
			}
			rt := s.rt
			if restarted {
				rt = s.restart()
			}
			s.requireEnded(t, rt.DestroyWithLostAgent(context.Background(), s.handle))
		})
	}
}

// Everything but a cancelled move takes an agent to have ended with its host.
func TestOthersLeaveAnAgentThatOutlivedItsHost(t *testing.T) {
	ctx := context.Background()
	destroy := func(s supervisedAgent, rt *conpty.Runtime) error { return rt.Destroy(ctx, s.handle) }
	create := func(s supervisedAgent, rt *conpty.Runtime) error { _, err := rt.Create(ctx, s.cfg); return err }
	for name, steps := range map[string][]func(supervisedAgent, *conpty.Runtime) error{
		"archive":                  {destroy},
		"reviewer start":           {destroy, create},
		"restore, start by itself": {create},
		"resume, which looks before": {func(s supervisedAgent, rt *conpty.Runtime) error {
			if alive, err := rt.IsAlive(ctx, s.handle); alive || err != nil {
				return fmt.Errorf("IsAlive = %t, %w", alive, err)
			}
			return nil
		}, create},
	} {
		for service, restarted := range map[string]bool{"same service": false, "restarted service": true} {
			t.Run(name+"/"+service, func(t *testing.T) {
				s := startSupervisedAgent(t, "/bin/sh", "-c", stubbornAgent)
				s.killHost(t)
				rt := s.rt
				if restarted {
					rt = s.restart()
				}
				t.Cleanup(func() { _ = rt.Destroy(ctx, s.handle) })
				for i, step := range steps {
					if err := step(s, rt); err != nil {
						t.Fatalf("step %d: %v", i+1, err)
					}
				}
				if !processalive.Alive(s.agent) || !processalive.Alive(s.supervisor) {
					t.Fatalf("agent running %t, supervisor running %t, want both untouched", processalive.Alive(s.agent), processalive.Alive(s.supervisor))
				}
			})
		}
	}
}

func TestStopEndsTheAgentOfAHostItHadToKill(t *testing.T) {
	for name, script := range map[string]string{"obeys a hangup": agentRuns, "ignores every signal it can": stubbornAgent} {
		t.Run(name, func(t *testing.T) {
			s := startSupervisedAgent(t, "/bin/sh", "-c", script)
			if err := syscall.Kill(s.host, syscall.SIGSTOP); err != nil {
				t.Fatal(err)
			}
			s.requireEnded(t, s.rt.Destroy(context.Background(), s.handle))
		})
	}
}

// The terminal hangs up on its session's leader and its foreground group. An
// agent in neither never heard of it, and must not hear of it from its supervisor.
func TestKilledHostHangsUpOnlyOnAgentsItsTerminalReaches(t *testing.T) {
	for left, lives := range map[string]bool{"group": true, "session": true, "foreground": false} {
		t.Run(left, func(t *testing.T) {
			s := startSupervisedAgent(t, os.Args[0], leavingAgentEnv, left)
			s.killHost(t)
			waitFor(t, "its supervisor to end", func() bool { return !processalive.Alive(s.supervisor) })
			if !lives {
				waitFor(t, "the agent to end", func() bool { return !processalive.Alive(s.agent) })
				return
			}
			time.Sleep(200 * time.Millisecond)
			if !processalive.Alive(s.agent) {
				t.Fatal("an agent its terminal does not reach was ended")
			}
		})
	}
}

// The supervisor outlives a hangup, and a death it reports shows as a crash.
func TestOnlyACrashIsReportedAsFailed(t *testing.T) {
	for name, tc := range map[string]struct {
		script string
		end    func(supervisedAgent) error
		failed int32
	}{
		"crash":                 {crashingAgent, func(s supervisedAgent) error { return os.WriteFile(s.file+".crash", nil, 0o600) }, 1},
		"stop, obeys a hangup":  {agentRuns, func(s supervisedAgent) error { return s.rt.Destroy(context.Background(), s.handle) }, 0},
		"stop, ignores hangups": {terminatedAgent, func(s supervisedAgent) error { return s.rt.Destroy(context.Background(), s.handle) }, 0},
		"cancelled move, host lost": {stubbornAgent, func(s supervisedAgent) error {
			_ = syscall.Kill(s.host, syscall.SIGKILL)
			return s.rt.DestroyWithLostAgent(context.Background(), s.handle)
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s := startSupervisedAgent(t, "/bin/sh", "-c", tc.script)
			if err := tc.end(s); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the supervisor to end", func() bool { return !processalive.Alive(s.supervisor) })
			time.Sleep(50 * time.Millisecond)
			if s.failed.Load() != tc.failed || s.reports.Load() != tc.failed {
				t.Fatalf("%d deaths in %d reports, want %d", s.failed.Load(), s.reports.Load(), tc.failed)
			}
		})
	}
}

func TestOrdinaryStopLeavesNoSupervisedAgent(t *testing.T) {
	for name, script := range map[string]string{"obeys a hangup": agentRuns, "ends on terminate": terminatedAgent, "ignores both": stubbornAgent} {
		t.Run(name, func(t *testing.T) {
			s := startSupervisedAgent(t, "/bin/sh", "-c", script)
			s.requireEnded(t, s.rt.Destroy(context.Background(), s.handle))
		})
	}
}

// A stop hangs up on the whole group, so the agent can hear of it twice.
func TestAgentHasTimeToSaveWhenItsTerminalEnds(t *testing.T) {
	for name, end := range map[string]func(*testing.T, supervisedAgent){
		"ordinary stop": func(t *testing.T, s supervisedAgent) {
			if err := s.rt.Destroy(context.Background(), s.handle); err != nil {
				t.Fatal(err)
			}
		},
		"killed host": func(t *testing.T, s supervisedAgent) { s.killHost(t) },
	} {
		t.Run(name, func(t *testing.T) {
			s := startSupervisedAgent(t, os.Args[0], savingAgentEnv)
			end(t, s)
			waitFor(t, "the agent to end", func() bool { return !processalive.Alive(s.agent) })
			if _, err := os.Stat(s.file + ".saved"); err != nil {
				t.Fatal("the agent was ended before it had saved")
			}
		})
	}
}
