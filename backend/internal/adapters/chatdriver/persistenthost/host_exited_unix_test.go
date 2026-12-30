//go:build !windows

package persistenthost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
)

func killHost(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "chat host exit", func() bool { return processalive.Exited(pid) })
}

func TestOnlyHostExitedForAKilledHost(t *testing.T) {
	ctx := context.Background()
	cfg, _, d, _ := startFencedHost(t, "exited-host")
	killHost(t, d.PID)

	gone := Shutdown(ctx, cfg.DataDir, cfg.SessionID)
	if pid, only := OnlyHostExited(gone); !only || pid != d.PID || !errors.Is(gone, ErrOwnershipInconclusive) {
		t.Fatalf("Shutdown = %v (only host exited %v, pid %d), want host %d reported exited", gone, only, pid, d.PID)
	}
	// Resume stays blocked, before and after a stop attempt.
	if _, err := ConnectOrStart(ctx, cfg); !errors.Is(err, ErrOwnershipInconclusive) {
		t.Fatalf("ConnectOrStart = %v, want the killed host to stay fenced", err)
	}
	if len(launchRecords(t, cfg)) == 0 {
		t.Fatal("reporting the host exited removed its launch records")
	}

	other := errors.New("disk full")
	for name, tc := range map[string]struct {
		err  error
		only bool
	}{
		"nothing":                 {},
		"another failure":         {err: other},
		"joined to another":       {err: errors.Join(gone, other)},
		"another joined to it":    {err: errors.Join(other, gone)},
		"twice":                   {err: errors.Join(gone, gone), only: true},
		"plain inconclusive host": {err: ErrOwnershipInconclusive},
	} {
		if _, only := OnlyHostExited(tc.err); only != tc.only {
			t.Errorf("%s: only host exited = %v, want %v", name, only, tc.only)
		}
	}

	// A second record naming a running process, then a lock naming one.
	token, err := reserveLaunchIntent(cfg.DataDir, cfg.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := publishLaunchReady(cfg.DataDir, cfg.SessionID, token, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	// Records are probed in map order, so ask often enough to meet both orders.
	for range 40 {
		err := Shutdown(ctx, cfg.DataDir, cfg.SessionID)
		if _, only := OnlyHostExited(err); only || !errors.Is(err, ErrOwnershipInconclusive) {
			t.Fatalf("with a second, live record: Shutdown = %v, want it refused", err)
		}
	}
	clearLaunchIntent(cfg.DataDir, cfg.SessionID, token)
	// Another killed host, whose agent nothing here has ended.
	dead := exec.Command("true")
	if err := dead.Run(); err != nil {
		t.Fatal(err)
	}
	if token, err = reserveLaunchIntent(cfg.DataDir, cfg.SessionID); err != nil {
		t.Fatal(err)
	}
	if err := publishLaunchReady(cfg.DataDir, cfg.SessionID, token, dead.Process.Pid); err != nil {
		t.Fatal(err)
	}
	for range 40 {
		err := Shutdown(ctx, cfg.DataDir, cfg.SessionID)
		if _, only := OnlyHostExited(err); only || !errors.Is(err, ErrOwnershipInconclusive) {
			t.Fatalf("with a second dead host: Shutdown = %v, want it refused", err)
		}
	}
	clearLaunchIntent(cfg.DataDir, cfg.SessionID, token)
	lock, err := lockPath(cfg.DataDir, cfg.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	err = Shutdown(ctx, cfg.DataDir, cfg.SessionID)
	if _, only := OnlyHostExited(err); err == nil || only {
		t.Fatalf("with a live lock holder: Shutdown = %v, want it refused", err)
	}
}

// startOrphanableHost runs a host whose agent is script; it writes its pid to "$1", a helper's to "$2".
func startOrphanableHost(t *testing.T, script string) (cfg Config, d Descriptor, agent int, helperFile string) {
	t.Helper()
	dir := t.TempDir()
	agentFile := filepath.Join(dir, "agent.pid")
	helperFile = filepath.Join(dir, "helper.pid")
	cfg = Config{
		SessionID: "orphanable-host", DataDir: t.TempDir(), Workdir: dir, Env: os.Environ(),
		Argv: []string{"/bin/sh", "-c", script, "sh", agentFile, helperFile},
	}
	transport, err := ConnectOrStart(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = transport.Stdin.Close() })
	d = awaitDescriptor(t, cfg.DataDir, cfg.SessionID)
	t.Cleanup(func() { _ = syscall.Kill(d.PID, syscall.SIGKILL) })
	agent = awaitPID(t, agentFile)
	t.Cleanup(func() { _ = syscall.Kill(-agent, syscall.SIGKILL) })
	return cfg, d, agent, helperFile
}

func awaitPID(t *testing.T, path string) (pid int) {
	t.Helper()
	waitUntil(t, "pid file", func() bool {
		b, _ := os.ReadFile(path) //nolint:gosec // Test-owned temporary path.
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		return pid > 0
	})
	return pid
}

func editDescriptor(t *testing.T, cfg Config, edit func(map[string]any)) {
	t.Helper()
	path, err := descriptorPath(cfg.DataDir, cfg.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path) //nolint:gosec // Test-owned temporary path.
	if err != nil {
		t.Fatal(err)
	}
	descriptor := map[string]any{}
	if err := json.Unmarshal(b, &descriptor); err != nil {
		t.Fatal(err)
	}
	edit(descriptor)
	if b, err = json.Marshal(descriptor); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func requireStopPasses(t *testing.T, cfg Config, hostPID int) {
	t.Helper()
	err := Shutdown(context.Background(), cfg.DataDir, cfg.SessionID)
	if pid, only := OnlyHostExited(err); !only || pid != hostPID {
		t.Fatalf("Shutdown = %v (passes %v, pid %d), want it to pass for host %d", err, only, pid, hostPID)
	}
}

func requireStopRefused(t *testing.T, cfg Config) {
	t.Helper()
	err := Shutdown(context.Background(), cfg.DataDir, cfg.SessionID)
	if _, only := OnlyHostExited(err); only || !errors.Is(err, ErrOwnershipInconclusive) {
		t.Fatalf("Shutdown = %v (passes %v), want it refused", err, only)
	}
}

func requireResumeRefused(t *testing.T, cfg Config) {
	t.Helper()
	if _, err := ConnectOrStart(context.Background(), cfg); !errors.Is(err, ErrOwnershipInconclusive) {
		t.Fatalf("ConnectOrStart = %v, want the killed host to stay fenced", err)
	}
}

func TestStoppingAKilledHostEndsItsAgent(t *testing.T) {
	for name, script := range map[string]string{
		"agent ignores the closed input": `echo $$ >"$1"; exec sleep 600`,
		"agent ignores SIGTERM too":      `trap '' TERM; echo $$ >"$1"; exec sleep 600`,
	} {
		t.Run(name, func(t *testing.T) {
			cfg, d, agent, _ := startOrphanableHost(t, script)
			killHost(t, d.PID)
			requireResumeRefused(t, cfg)
			if !processalive.Alive(agent) {
				t.Fatal("the agent ended before the stop: resume must not signal it")
			}
			requireStopPasses(t, cfg, d.PID)
			if !processGroupGone(agent) {
				t.Fatalf("agent group %d is still running after a stop that passed", agent)
			}
			requireResumeRefused(t, cfg)
			requireStopPasses(t, cfg, d.PID)
		})
	}
}

func TestStoppingAKilledHostWithNoRecordOfItsAgentIsRefused(t *testing.T) {
	cfg, d, agent, _ := startOrphanableHost(t, `echo $$ >"$1"; exec sleep 600`)
	killHost(t, d.PID)
	editDescriptor(t, cfg, func(descriptor map[string]any) {
		delete(descriptor, "providerPid")
		delete(descriptor, "providerStart")
	})
	requireStopRefused(t, cfg)
	if !processalive.Alive(agent) {
		t.Fatal("an unrecorded agent was signalled")
	}
}

func TestStoppingAKilledHostWaitsForWhatItsAgentLeftBehind(t *testing.T) {
	cfg, d, agent, helperFile := startOrphanableHost(t, `sleep 600 & echo $! >"$2"; echo $$ >"$1"; wait`)
	helper := awaitPID(t, helperFile)
	t.Cleanup(func() { _ = syscall.Kill(helper, syscall.SIGKILL) })
	killHost(t, d.PID)
	if err := syscall.Kill(agent, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "agent exit", func() bool { return processalive.Exited(agent) })

	requireStopRefused(t, cfg)
	if !processalive.Alive(helper) {
		t.Fatal("a group with no leader was signalled")
	}
	if err := syscall.Kill(helper, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "helper exit", func() bool { return processGroupGone(agent) })
	requireStopPasses(t, cfg, d.PID)
}

// A number the kernel gave out again names somebody else's process group.
func TestStoppingAKilledHostNeverSignalsAReusedPID(t *testing.T) {
	cfg, d, _, _ := startOrphanableHost(t, `echo $$ >"$1"; exec sleep 600`)
	var stranger *exec.Cmd
	for {
		stranger = exec.Command("sleep", "600")
		stranger.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := stranger.Start(); err != nil {
			t.Fatal(err)
		}
		// Linux records starts in 10 ms steps: one equal to the agent's would pass for it.
		if d.ProviderStart == "" || providerStartRecord(stranger.Process.Pid) != d.ProviderStart {
			break
		}
		_ = stranger.Process.Kill()
		_ = stranger.Wait()
	}
	t.Cleanup(func() { _ = stranger.Process.Kill(); _ = stranger.Wait() })
	killHost(t, d.PID)
	editDescriptor(t, cfg, func(descriptor map[string]any) { descriptor["providerPid"] = stranger.Process.Pid })

	requireStopPasses(t, cfg, d.PID)
	if !processalive.Alive(stranger.Process.Pid) {
		t.Fatal("a stranger holding a reused pid was signalled")
	}
}

// startSharedSessions kills a shared host of two sessions whose agent ignores its closed input.
func startSharedSessions(t *testing.T) (cfg Config, agent int) {
	t.Helper()
	agentFile := filepath.Join(t.TempDir(), "agent.pid")
	cfg = Config{
		ShareCodex: true, DataDir: t.TempDir(), Workdir: t.TempDir(), Env: os.Environ(),
		Argv: []string{"/bin/sh", "-c", `echo $$ >"$1"; exec sleep 600`, "sh", agentFile},
	}
	for _, id := range []string{"second", "first"} {
		cfg.SessionID = id
		transport, err := ConnectOrStart(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = transport.Stdin.Close() })
	}
	host := awaitDescriptor(t, cfg.DataDir, "first").PID
	t.Cleanup(func() { _ = syscall.Kill(host, syscall.SIGKILL) })
	agent = awaitPID(t, agentFile)
	t.Cleanup(func() { _ = syscall.Kill(-agent, syscall.SIGKILL) })
	killHost(t, host)
	return cfg, agent
}

func TestStoppingASessionOfAKilledSharedHostEndsItsAgent(t *testing.T) {
	cfg, agent := startSharedSessions(t)
	for _, id := range []string{"first", "second"} {
		if err := Shutdown(context.Background(), cfg.DataDir, id); err != nil {
			t.Fatalf("stop %s: %v", id, err)
		}
		if !processGroupGone(agent) {
			t.Fatalf("agent group %d is still running after %s stopped", agent, id)
		}
	}
}

func TestStoppingASessionOfAKilledSharedHostWithoutAFullRecord(t *testing.T) {
	older := []string{"providerPid", "providerStart"}
	for name, tc := range map[string]struct {
		drop     []string
		rebooted bool
		refused  bool
	}{
		"from an older host":                 {drop: older, refused: true},
		"from an older host before a reboot": {drop: older, rebooted: true},
		"with no start time":                 {drop: []string{"providerStart"}, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, agent := startSharedSessions(t)
			editDescriptor(t, cfg, func(descriptor map[string]any) {
				for _, field := range tc.drop {
					delete(descriptor, field)
				}
			})
			if tc.rebooted {
				(&sharedChats{t: t, dataDir: cfg.DataDir}).hostsFromAnEarlierBoot()
			}
			err := Shutdown(context.Background(), cfg.DataDir, cfg.SessionID)
			if tc.refused != errors.Is(err, ErrOwnershipInconclusive) || !tc.refused && err != nil {
				t.Fatalf("Shutdown = %v, want refused %v", err, tc.refused)
			}
			if !processalive.Alive(agent) {
				t.Fatal("an agent without a full record was signalled")
			}
		})
	}
}

// After a reboot the numbers start again, so another boot's record names nobody of ours.
func TestStoppingASessionRecordedOnAnotherBootSignalsNobody(t *testing.T) {
	boot, err := currentBootIdentity()
	if err != nil {
		t.Fatal(err)
	}
	source, _, _ := strings.Cut(boot, ":")
	for name, script := range map[string]string{
		"a stranger's group with its leader":    `echo $$ >"$1"; exec sleep 600`,
		"a stranger's group without its leader": `sleep 600 >/dev/null 2>&1 & echo $! >"$1"`,
	} {
		t.Run(name, func(t *testing.T) {
			cfg, _ := startSharedSessions(t)
			memberFile := filepath.Join(t.TempDir(), "member.pid")
			stranger := exec.Command("sh", "-c", script, "sh", memberFile) //nolint:gosec // Fixed test helper command.
			stranger.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := stranger.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = syscall.Kill(-stranger.Process.Pid, syscall.SIGKILL); _ = stranger.Wait() })
			member := awaitPID(t, memberFile)
			// The same number and, as Linux could give it, the same start.
			start := processStartTime(stranger.Process.Pid)
			if member != stranger.Process.Pid {
				if err := stranger.Wait(); err != nil {
					t.Fatal(err)
				}
				start = "1"
			}
			editDescriptor(t, cfg, func(descriptor map[string]any) {
				descriptor["providerPid"] = stranger.Process.Pid
				descriptor["providerStart"] = source + ":another-boot " + start
			})

			if err := Shutdown(context.Background(), cfg.DataDir, cfg.SessionID); err != nil {
				t.Errorf("Shutdown = %v, want the reboot to have ended the group", err)
			}
			if !processalive.Alive(member) {
				t.Error("a stranger was signalled")
			}
		})
	}
}

func TestRunningHostIsNotReportedExited(t *testing.T) {
	for name, hang := range map[string]func(t *testing.T, cfg Config, d Descriptor){
		"frozen": func(t *testing.T, _ Config, d Descriptor) {
			if err := syscall.Kill(d.PID, syscall.SIGSTOP); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = syscall.Kill(d.PID, syscall.SIGCONT) })
		},
		"will not stop": func(t *testing.T, cfg Config, d Descriptor) {
			d.Token = "not-its-token"
			b, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			path, err := descriptorPath(cfg.DataDir, cfg.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, b, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, _, d, _ := startFencedHost(t, "running-host")
			hang(t, cfg, d)
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			err := Shutdown(ctx, cfg.DataDir, cfg.SessionID)
			if _, only := OnlyHostExited(err); err == nil || only {
				t.Fatalf("Shutdown = %v, want a failure that is not an exited host", err)
			}
		})
	}
}

// sharedChats opens conversations of one project, which share one agent process.
type sharedChats struct {
	t       *testing.T
	claude  bool
	dataDir string
	workdir string
	agent   string
}

func newSharedChats(t *testing.T, claude bool) *sharedChats {
	t.Helper()
	agent := filepath.Join(t.TempDir(), "agent")
	script := "#!/bin/sh\nexec '" + os.Args[0] + "' \"$@\"\n"
	if err := os.WriteFile(agent, []byte(script), 0o700); err != nil { //nolint:gosec // Test-owned agent script.
		t.Fatal(err)
	}
	return &sharedChats{t: t, claude: claude, dataDir: t.TempDir(), workdir: t.TempDir(), agent: agent}
}

func forBothProviders(t *testing.T, run func(t *testing.T, chats *sharedChats)) {
	t.Helper()
	for name, claude := range map[string]bool{"codex": false, "claude": true} {
		t.Run(name, func(t *testing.T) { run(t, newSharedChats(t, claude)) })
	}
}

func (s *sharedChats) config(id string) Config {
	cfg := Config{SessionID: id, DataDir: s.dataDir, Workdir: s.workdir}
	if !s.claude {
		cfg.ShareCodex = true
		cfg.Env = append(os.Environ(), "AO_CHAT_HOST_PROVIDER_HELPER=1")
		cfg.Argv = []string{s.agent, "-test.run=TestProviderHelper"}
		return cfg
	}
	cfg.Protocol, cfg.OwnershipFingerprint = ProtocolACP, "workspace-"+id
	cfg.Prepare = func(context.Context) (PreparedProvider, error) {
		return PreparedProvider{
			ShareClaude: true, Argv: []string{s.agent, "-test.run=TestClaudePoolHelper"},
			Env: append(os.Environ(), "AO_TEST_CLAUDE_POOL=1", "AO_SESSION_ID="+id, "AO_BROWSER_CAPABILITY=test-"+id),
		}, nil
	}
	return cfg
}

func (s *sharedChats) connect(id string, within time.Duration) (*Transport, error) {
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	transport, err := ConnectOrStart(ctx, s.config(id))
	if err == nil {
		s.t.Cleanup(func() {
			_ = transport.Stdin.Close()
			_ = Shutdown(context.Background(), s.dataDir, id)
		})
		d := awaitDescriptor(s.t, s.dataDir, id)
		s.t.Cleanup(func() {
			if d.ProviderPID > 1 && processalive.Alive(d.PID) {
				_ = syscall.Kill(-d.ProviderPID, syscall.SIGKILL)
				_ = syscall.Kill(d.PID, syscall.SIGKILL)
			}
		})
	}
	return transport, err
}

// works opens id, gets an answer from the agent and returns the host's pid.
func (s *sharedChats) works(id string) int {
	s.t.Helper()
	transport, err := s.connect(id, 8*time.Second)
	if err != nil {
		s.t.Fatalf("open %s: %v", id, err)
	}
	if transport.SharedClaude != s.claude || transport.SharedCodex == s.claude {
		s.t.Fatalf("%s is not on a shared host", id)
	}
	_ = transport.Stdin.(net.Conn).SetReadDeadline(time.Now().Add(5 * time.Second))
	sendFrame(s.t, transport, `{"id":1,"method":"session/prompt","params":{"prompt":[]}}`)
	readFrame(s.t, transport.Stdout.(*bufio.Reader))
	return awaitDescriptor(s.t, s.dataDir, id).PID
}

func (s *sharedChats) refused(id string) {
	s.t.Helper()
	started := time.Now()
	_, err := s.connect(id, 8*time.Second)
	if !errors.Is(err, ErrOwnershipInconclusive) || time.Since(started) > 3*time.Second {
		s.t.Fatalf("open %s = %v after %s, want it refused at once", id, err, time.Since(started))
	}
}

func (s *sharedChats) sharedHosts() int {
	s.t.Helper()
	dir := codexServersDir
	if s.claude {
		dir = claudeServersDir
	}
	entries, err := os.ReadDir(filepath.Join(s.dataDir, dir, "chat-hosts"))
	if err != nil {
		s.t.Fatal(err)
	}
	return len(entries)
}

// killedHost leaves two conversations whose shared host was killed.
func (s *sharedChats) killedHost() int {
	s.t.Helper()
	host := s.works("old-a")
	if s.works("old-b") != host {
		s.t.Fatal("two chats of one project started two hosts")
	}
	killHost(s.t, host)
	return host
}

func (s *sharedChats) readyRecord() string {
	s.t.Helper()
	records, err := filepath.Glob(filepath.Join(s.dataDir, "*-servers", "chat-hosts", "*", "host.launch.*.ready.json"))
	if err != nil || len(records) != 1 {
		s.t.Fatalf("launch records = %v (%v), want one", records, err)
	}
	return records[0]
}

func (s *sharedChats) hostsFromAnEarlierBoot() {
	s.t.Helper()
	path := s.readyRecord()
	var ready launchReady
	if err := readLaunchJSON(path, &ready); err != nil {
		s.t.Fatal(err)
	}
	ready.BootID = earlierBoot(s.t)
	b, err := json.Marshal(ready)
	if err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func earlierBoot(t *testing.T) string {
	t.Helper()
	current, err := currentBootIdentity()
	if err != nil {
		t.Fatal(err)
	}
	source, _, _ := strings.Cut(current, ":")
	return source + ":00000000-0000-0000-0000-000000000000"
}

func TestKilledSharedHostBlocksOnlyItsOwnConversations(t *testing.T) {
	forBothProviders(t, func(t *testing.T, chats *sharedChats) {
		dead := chats.killedHost()
		chats.refused("old-a")
		fresh := chats.works("new-a")
		if fresh == dead || chats.works("new-b") != fresh {
			t.Fatal("new chats did not share one fresh host")
		}
		chats.refused("old-a")
		editDescriptor(t, chats.config("old-b"), func(d map[string]any) {
			delete(d, "providerPid")
			delete(d, "providerStart")
		})
		chats.refused("old-b")

		killHost(t, fresh)
		if third := chats.works("new-c"); third == fresh || third == dead {
			t.Fatal("a second killed host was used again")
		}
		chats.refused("old-a")
		chats.refused("new-a")
	})
}

func TestKilledSharedHostStillBlocksAfterTheAppUpdates(t *testing.T) {
	forBothProviders(t, func(t *testing.T, chats *sharedChats) {
		// An agent that outlives its closed input, as one that survives a killed host does.
		script := "#!/bin/sh\n'" + os.Args[0] + "' \"$@\"\nexec sleep 600\n"
		if err := os.WriteFile(chats.agent, []byte(script), 0o700); err != nil { //nolint:gosec // Test-owned agent script.
			t.Fatal(err)
		}
		chats.killedHost()
		old := awaitDescriptor(t, chats.dataDir, "old-a")
		t.Cleanup(func() { _ = syscall.Kill(-old.ProviderPID, syscall.SIGKILL) })
		updated := time.Now().Add(time.Hour)
		if err := os.Chtimes(chats.agent, updated, updated); err != nil {
			t.Fatal(err)
		}
		chats.refused("old-a")

		fresh, err := chats.connect("new-a", 8*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_ = fresh.Stdin.(net.Conn).SetReadDeadline(time.Now().Add(8 * time.Second))
		answers := func() {
			t.Helper()
			sendFrame(t, fresh, `{"id":2,"method":"session/set_mode","params":{}}`)
			readFrame(t, fresh.Stdout.(*bufio.Reader))
		}
		answers()
		chats.refused("old-a")
		now := awaitDescriptor(t, chats.dataDir, "old-a")
		if now.PID != old.PID || now.ProviderPID != old.ProviderPID || now.ProviderStart != old.ProviderStart {
			t.Fatalf("record of old-a = %+v, want it unchanged from %+v", now, old)
		}
		if processGroupGone(old.ProviderPID) {
			t.Fatal("the old agent ended before old-a was stopped")
		}
		if err := Shutdown(context.Background(), chats.dataDir, "old-a"); err != nil {
			t.Fatal(err)
		}
		if !processGroupGone(old.ProviderPID) {
			t.Fatalf("old agent group %d is still running after old-a stopped", old.ProviderPID)
		}
		answers()
		chats.refused("old-a")
	})
}

func TestReconcileKeepsTheRecordOfAKilledSharedConversation(t *testing.T) {
	chats := newSharedChats(t, false)
	chats.killedHost()
	if err := Reconcile(context.Background(), chats.dataDir, nil, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	chats.refused("old-a")

	chats.hostsFromAnEarlierBoot()
	editDescriptor(t, chats.config("old-a"), func(d map[string]any) {
		d["providerStart"] = earlierBoot(t) + " 1"
	})
	if err := Reconcile(context.Background(), chats.dataDir, nil, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if _, err := readDescriptor(chats.dataDir, "old-a"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("record after a reboot: %v, want it removed", err)
	}
}

func TestTwoStartsAfterAKilledSharedHostShareOneNewHost(t *testing.T) {
	forBothProviders(t, func(t *testing.T, chats *sharedChats) {
		chats.killedHost()
		var wg sync.WaitGroup
		failed := make(chan error, 2)
		for _, id := range []string{"new-a", "new-b"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := chats.connect(id, 8*time.Second); err != nil {
					failed <- err
				}
			}()
		}
		wg.Wait()
		select {
		case err := <-failed:
			t.Fatal(err)
		default:
		}
		if awaitDescriptor(t, chats.dataDir, "new-a").PID != awaitDescriptor(t, chats.dataDir, "new-b").PID {
			t.Fatal("two starts made two hosts")
		}
		if hosts := chats.sharedHosts(); hosts != 2 {
			t.Fatalf("shared host records = %d, want the killed one and one new one", hosts)
		}
	})
}

func TestCleanEndOfASharedConversationLeavesNoBlock(t *testing.T) {
	for name, end := range map[string]func(t *testing.T, chats *sharedChats, d Descriptor){
		"stopped": func(t *testing.T, chats *sharedChats, _ Descriptor) {
			if err := Shutdown(context.Background(), chats.dataDir, "old"); err != nil {
				t.Fatal(err)
			}
		},
		"host asked to end": func(t *testing.T, _ *sharedChats, d Descriptor) {
			if err := syscall.Kill(d.PID, syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "chat host exit", func() bool { return processalive.Exited(d.PID) })
		},
		"agent killed": func(t *testing.T, _ *sharedChats, d Descriptor) {
			if err := syscall.Kill(-d.ProviderPID, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "chat host exit", func() bool { return processalive.Exited(d.PID) })
		},
	} {
		t.Run(name, func(t *testing.T) {
			forBothProviders(t, func(t *testing.T, chats *sharedChats) {
				chats.works("old")
				end(t, chats, awaitDescriptor(t, chats.dataDir, "old"))
				chats.works("old")
			})
		})
	}
}

func TestKilledSharedHostFromBeforeAReboot(t *testing.T) {
	forBothProviders(t, func(t *testing.T, chats *sharedChats) {
		chats.killedHost()
		chats.hostsFromAnEarlierBoot()
		chats.works("old-a")
		if hosts := chats.sharedHosts(); hosts != 1 {
			t.Fatalf("shared host records = %d, want the first name used again", hosts)
		}
	})
}

func TestUnreadableSharedHostRecordKeepsConversationBlocked(t *testing.T) {
	chats := newSharedChats(t, false)
	chats.killedHost()
	if err := os.WriteFile(chats.readyRecord(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	chats.refused("old-a")
}

func TestSilentSharedHostStartsNoSecondHost(t *testing.T) {
	forBothProviders(t, func(t *testing.T, chats *sharedChats) {
		host := chats.works("old")
		if err := syscall.Kill(host, syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = syscall.Kill(host, syscall.SIGCONT) })
		if _, err := chats.connect("new", 3*time.Second); err == nil {
			t.Fatal("a silent host was passed by")
		}
		if _, err := chats.connect("old", 3*time.Second); err == nil {
			t.Fatal("a silent host's conversation was opened elsewhere")
		}
		if hosts := chats.sharedHosts(); hosts != 1 {
			t.Fatalf("shared host records = %d, want one", hosts)
		}
	})
}
