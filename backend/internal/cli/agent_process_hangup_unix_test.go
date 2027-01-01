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
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/runtime/conpty"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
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

func TestStoppedAgentEndsWithAKilledHost(t *testing.T) {
	s := startSupervisedAgent(t, "/bin/sh", "-c", agentRuns)
	if err := syscall.Kill(s.agent, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	s.killHost(t)
	waitFor(t, "the agent to end", func() bool { return !processalive.Alive(s.agent) })
	waitFor(t, "its supervisor to end", func() bool { return !processalive.Alive(s.supervisor) })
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

// A host tells its agent to end and waits for it. It can be lost in that moment.
func TestStopEndsTheAgentOfAHostLostDuringItsOwnStop(t *testing.T) {
	ctx := context.Background()
	cancel := func(s supervisedAgent) error { return s.rt.DestroyWithLostAgent(ctx, s.handle) }
	stop := func(s supervisedAgent) error { return s.rt.Destroy(ctx, s.handle) }
	for name, tc := range map[string]struct {
		lose syscall.Signal
		stop func(supervisedAgent) error
	}{
		"cancelled move, host killed": {syscall.SIGKILL, cancel},
		"cancelled move, host hangs":  {syscall.SIGSTOP, cancel},
		"ordinary stop, host hangs":   {syscall.SIGSTOP, stop},
	} {
		t.Run(name, func(t *testing.T) {
			s := startSupervisedAgent(t, "/bin/sh", "-c", busyAgent)
			go func() {
				for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
					if _, err := os.Stat(s.file + ".told"); err == nil {
						_ = syscall.Kill(s.host, tc.lose)
						return
					}
				}
			}()
			s.requireEnded(t, tc.stop(s))
		})
	}
}

// Its agent may still be saving, but one that goes on does not keep it for ever.
func TestSupervisorToldToEndWaitsForItsAgent(t *testing.T) {
	for name, tc := range map[string]struct {
		agent []string
		waits bool
	}{
		"agent goes on":                       {[]string{"/bin/sh", "-c", stubbornAgent}, true},
		"agent ends":                          {[]string{"/bin/sh", "-c", crashingAgent}, false},
		"agent in a process group of its own": {[]string{os.Args[0], leavingAgentEnv, "group"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			s := startSupervisedAgent(t, tc.agent...)
			told := time.Now()
			if err := syscall.Kill(s.supervisor, syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(s.file+".crash", nil, 0o600); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "the supervisor to end", func() bool { return !processalive.Alive(s.supervisor) })
			if waited := time.Since(told); waited >= supervisorGrace != tc.waits || s.reports.Load() != 0 {
				t.Fatalf("the supervisor ended after %v with %d reports, want none, and a wait of %v: %t", waited, s.reports.Load(), supervisorGrace, tc.waits)
			}
		})
	}
}

// Without its terminal, only the leader of its group tells whose agent it is.
func TestSupervisorToldToEndStaysOnceItsTerminalIsGone(t *testing.T) {
	s := startSupervisedAgent(t, "/bin/sh", "-c", stubbornAgent)
	if err := syscall.Kill(s.supervisor, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	s.killHost(t)
	time.Sleep(supervisorGrace + time.Second)
	if !processalive.Alive(s.supervisor) {
		t.Fatal("the supervisor ended before its agent")
	}
	s.requireEnded(t, s.rt.DestroyWithLostAgent(context.Background(), s.handle))
}

// A signal that is ignored when the supervisor starts is ignored by its agent too.
func TestAgentStillIgnoresWhatItsSupervisorIgnored(t *testing.T) {
	dir := t.TempDir()
	survived := filepath.Join(dir, "survived")
	cmd := exec.Command("/bin/sh", "-c", `trap "" HUP INT; exec "$0" agent-process supervise --session ao-7 --launch launch-3 -- /bin/sh -c 'kill -HUP $$; kill -INT $$; : > "$0"' "$1"`, os.Args[0], survived)
	cmd.Env = append(os.Environ(), "AO_RUN_FILE="+filepath.Join(dir, "running.json"), "AO_DATA_DIR="+dir)
	out, err := cmd.CombinedOutput()
	if _, missing := os.Stat(survived); err != nil || missing != nil {
		t.Fatalf("the agent was ended by a signal it was to ignore: %v\n%s", err, out)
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

// What a supervisor reports of an agent shows as a crash or an exit, so it says
// nothing of one whose terminal was taken away.
func TestNothingIsReportedAfterAHangup(t *testing.T) {
	killHost := func(s supervisedAgent) error { return syscall.Kill(s.host, syscall.SIGKILL) }
	stop := func(s supervisedAgent) error { return s.rt.Destroy(context.Background(), s.handle) }
	for name, tc := range map[string]struct {
		script string
		end    func(supervisedAgent) error
		failed int32
	}{
		"crash":                            {crashingAgent, func(s supervisedAgent) error { return os.WriteFile(s.file+".crash", nil, 0o600) }, 1},
		"killed host, obeys a hangup":      {agentRuns, killHost, 0},
		"killed host, ends with its input": {readingAgent, killHost, 0},
		"hangup, terminal stays":           {agentRuns, func(s supervisedAgent) error { return syscall.Kill(s.supervisor, syscall.SIGHUP) }, 0},
		"stop, obeys a hangup":             {agentRuns, stop, 0},
		"stop, ignores hangups":            {terminatedAgent, stop, 0},
		"stop, host hangs": {agentRuns, func(s supervisedAgent) error {
			if err := syscall.Kill(s.host, syscall.SIGSTOP); err != nil {
				return err
			}
			return stop(s)
		}, 0},
		"cancelled move, host lost": {stubbornAgent, func(s supervisedAgent) error {
			_ = killHost(s)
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

// An agent can end with its input before its supervisor hears of the hangup, which
// here never comes: this terminal is not the supervisor's own.
func TestTheEndOfATerminalIsNoticedWithoutAHangup(t *testing.T) {
	for name, tc := range map[string]struct {
		open     func() (in, other *os.File, err error)
		reported string
	}{
		"terminal": {func() (*os.File, *os.File, error) { other, in, err := pty.Open(); return in, other, err }, ""},
		"pipe":     {os.Pipe, "/api/v1/sessions/ao-7/activity"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := setConfigEnv(t)
			srv, capture := activityServer(t, http.StatusOK, `{"ok":true}`)
			writeRunFileFor(t, cfg, srv)
			in, other, err := tc.open()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = in.Close(); _ = other.Close() })
			started := filepath.Join(t.TempDir(), "started")
			go func() {
				for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
					if _, err := os.Stat(started); err == nil {
						break
					}
				}
				_ = other.Close()
			}()
			if _, errOut, err := executeCLI(t, Deps{In: in, ProcessAlive: func(int) bool { return true }},
				"agent-process", "supervise", "--session", "ao-7", "--launch", "launch-3", "--", "sh", "-c", `: > "$0"; cat; exit 3`, started); err != nil {
				t.Fatalf("supervise: %v\nstderr=%s", err, errOut)
			}
			if capture.path != tc.reported {
				t.Fatalf("reported to %q, want %q", capture.path, tc.reported)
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
