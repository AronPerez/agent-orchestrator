//go:build darwin

package sessionmanager

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/runtime/conpty"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/runtime/tmux"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
)

// This test binary is also the PTY host of the test below, and the programs
// its terminals start: built here, macOS shows their environment, which it
// does not for its own.
func init() {
	if len(os.Args) > 1 && os.Args[1] == "pty-host" {
		os.Exit(conpty.RunHost(os.Args[2:], os.Stdout))
	}
	name := os.Getenv("AO_TEST_PROGRAM")
	if name == "" {
		return
	}
	// Apart from the terminal, as a dev server is.
	signal.Ignore(syscall.SIGHUP)
	_ = syscall.Setpgid(0, 0)
	file := filepath.Join(os.Getenv("AO_TEST_PIDS"), name+".pid")
	if os.WriteFile(file+".tmp", []byte(strconv.Itoa(os.Getpid())), 0o600) != nil || os.Rename(file+".tmp", file) != nil {
		os.Exit(1)
	}
	time.Sleep(2 * time.Minute)
	os.Exit(0)
}

// terminalScript starts, from one terminal, a program in the background, one
// that loses its parent at once, and one that does so outside the folder.
const terminalScript = `
AO_TEST_PROGRAM="$1server" "$AO_TEST_EXE" &
( AO_TEST_PROGRAM="$1detached" "$AO_TEST_EXE" & )
( cd "$AO_TEST_OUTSIDE" && AO_TEST_PROGRAM="$1outside" "$AO_TEST_EXE" & )
wait
`

func startedPID(t *testing.T, dir, name string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(filepath.Join(dir, name+".pid")); err == nil { //nolint:gosec // Test-owned temporary path.
			if pid, err := strconv.Atoi(string(b)); err == nil && pid > 1 {
				return pid
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s did not start", name)
	return 0
}

// Archiving a terminal session ends what it started, on tmux, which older
// sessions run on, and on the PTY host, which new ones do.
func TestArchiveEndsWhatATerminalSessionStarted(t *testing.T) {
	// Short, for tmux's socket path.
	root, err := os.MkdirTemp("/private/tmp", "ao-term-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("TMUX_TMPDIR", root)
	t.Setenv("TMUX", "")
	// Without it, a -race build sleeps a second before it exits.
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	for name, newRuntime := range map[string]func(t *testing.T) runtimeController{
		"tmux": func(t *testing.T) runtimeController {
			binary, err := exec.LookPath("tmux")
			if err != nil {
				t.Skip("no tmux")
			}
			socket := "ao-term-" + strconv.Itoa(os.Getpid())
			// The server of this test's own socket, under its own TMUX_TMPDIR.
			t.Cleanup(func() { _ = exec.Command(binary, "-L", socket, "kill-server").Run() }) //nolint:gosec // Test-owned socket.
			return tmux.New(tmux.Options{Binary: binary, SocketName: socket, Shell: "/bin/sh"})
		},
		"pty host": func(*testing.T) runtimeController {
			return conpty.New(conpty.Options{RunFilePath: filepath.Join(root, "running.json")})
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			rt := newRuntime(t)
			// Unique on this machine: what lost its parent is looked for by it.
			id := domain.SessionID("ao-term-lab-" + strconv.Itoa(os.Getpid()) + "-" + filepath.Base(t.TempDir()))
			pids, folder, outside := t.TempDir(), t.TempDir(), t.TempDir()
			t.Cleanup(func() {
				files, _ := filepath.Glob(filepath.Join(pids, "*.pid"))
				for _, file := range files {
					b, _ := os.ReadFile(file) //nolint:gosec // Test-owned temporary path.
					if pid, err := strconv.Atoi(string(b)); err == nil && pid > 1 {
						_ = syscall.Kill(pid, syscall.SIGKILL)
					}
				}
			})
			open := func(handle domain.SessionID, prefix string, extra map[string]string) ports.RuntimeHandle {
				env := map[string]string{
					"AO_SESSION_ID": string(id), "AO_TEST_EXE": exe, "AO_TEST_PIDS": pids, "AO_TEST_OUTSIDE": outside,
				}
				for k, v := range extra {
					env[k] = v
				}
				h, err := rt.Create(ctx, ports.RuntimeConfig{
					SessionID: handle, WorkspacePath: folder, Env: env,
					Argv: []string{"/bin/sh", "-c", terminalScript, "sh", prefix},
				})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = rt.Destroy(context.Background(), h) })
				return h
			}
			started := time.Now().Add(-time.Second)
			handle := open(id, "", nil)
			tab := open(id+"-tab", "tab-", map[string]string{"AO_SHELL_TERMINAL": "1"})
			for _, program := range []string{"server", "detached", "outside", "tab-server", "tab-detached", "tab-outside"} {
				startedPID(t, pids, program)
			}

			m, st, _, _ := newManager()
			m.runtime, m.dataDir = rt, t.TempDir()
			project := st.projects["mer"]
			project.Path = "/repo"
			st.projects["mer"] = project
			st.sessions[id] = domain.SessionRecord{
				ID: id, ProjectID: "mer", Kind: domain.KindWorker, Mode: domain.SessionModeTUI, CreatedAt: started,
				Activity: domain.Activity{State: domain.ActivityActive},
				Metadata: domain.SessionMetadata{WorkspacePath: folder, RuntimeHandleID: handle.ID},
			}

			began := time.Now()
			if _, err := m.Kill(ctx, id); err != nil {
				t.Fatal(err)
			}
			t.Logf("archive took %v", time.Since(began))

			for _, program := range []string{"server", "detached"} {
				pid := startedPID(t, pids, program)
				deadline := time.Now().Add(2 * time.Second)
				for !processalive.Exited(pid) && time.Now().Before(deadline) {
					time.Sleep(20 * time.Millisecond)
				}
				if !processalive.Exited(pid) {
					t.Errorf("%s is still running after the archive", program)
				}
			}
			// Closing the person's shell tab stops what it did before: not these.
			began = time.Now()
			if err := rt.Destroy(ctx, tab); err != nil {
				t.Fatal(err)
			}
			t.Logf("closing the shell tab took %v", time.Since(began))
			for _, program := range []string{"outside", "tab-server", "tab-detached"} {
				if !processalive.Alive(startedPID(t, pids, program)) {
					t.Errorf("%s was ended; want it left running", program)
				}
			}
		})
	}
}
