//go:build !windows

package persistenthost

import (
	"context"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
)

const outlivesItsHost = `echo $$ >"$1"; exec sleep 600`

func killGroup(t *testing.T, pgid int) {
	t.Helper()
	if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the agent's group to end", func() bool { return processGroupGone(pgid) })
}

// hostFiles is every file below dir with its content and time.
func hostFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(path) //nolint:gosec // Test-owned temporary path.
		if err != nil {
			return err
		}
		info, err := entry.Info()
		files[path] = info.ModTime().String() + string(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// expectKilledWithAgent also holds the look to reading alone.
func expectKilledWithAgent(t *testing.T, cfg Config, want bool) {
	t.Helper()
	before := hostFiles(t, cfg.DataDir)
	if got := KilledWithAgent(cfg.DataDir, cfg.SessionID); got != want {
		t.Fatalf("KilledWithAgent = %v, want %v", got, want)
	}
	if !maps.Equal(before, hostFiles(t, cfg.DataDir)) {
		t.Fatal("the look changed a record")
	}
}

func TestAHostKilledWithItsAgentIsProvenGoneAndStaysBlocked(t *testing.T) {
	cfg, d, agent, _ := startOrphanableHost(t, outlivesItsHost)
	expectKilledWithAgent(t, cfg, false)
	killHost(t, d.PID)
	expectKilledWithAgent(t, cfg, false)
	if !processalive.Alive(agent) {
		t.Fatal("the look ended the agent")
	}
	killGroup(t, agent)
	expectKilledWithAgent(t, cfg, true)
	requireResumeRefused(t, cfg)
	expectKilledWithAgent(t, cfg, true)
}

func TestASharedHostKilledWithItsAgentIsProvenGoneForEachChat(t *testing.T) {
	cfg, agent := startSharedSessions(t)
	for _, want := range []bool{false, true} {
		for _, id := range []string{"first", "second"} {
			cfg.SessionID = id
			expectKilledWithAgent(t, cfg, want)
		}
		if !want {
			killGroup(t, agent)
		}
	}
	requireResumeRefused(t, cfg)
	(&sharedChats{t: t, dataDir: cfg.DataDir}).hostsFromAnEarlierBoot()
	expectKilledWithAgent(t, cfg, false)
}

// Two shared hosts side by side: each chat is judged by the host and agent it uses.
func TestALivingSharedHostIsNotJudgedByAKilledOne(t *testing.T) {
	killed, agent := startSharedSessions(t)
	living := killed
	living.SessionID = "living"
	agentFile := filepath.Join(t.TempDir(), "agent.pid")
	living.Argv = []string{"/bin/sh", "-c", outlivesItsHost, "sh", agentFile}
	transport, err := ConnectOrStart(context.Background(), living)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = transport.Stdin.Close() })
	d := awaitDescriptor(t, living.DataDir, living.SessionID)
	livingAgent := awaitPID(t, agentFile)
	t.Cleanup(func() {
		_ = syscall.Kill(-livingAgent, syscall.SIGKILL)
		_ = syscall.Kill(d.PID, syscall.SIGKILL)
	})
	if livingAgent == agent {
		t.Fatal("both chats use one agent")
	}

	killGroup(t, agent)
	expectKilledWithAgent(t, killed, true)
	expectKilledWithAgent(t, living, false)
	if !processalive.Alive(d.PID) || !processalive.Alive(livingAgent) {
		t.Fatal("the living host or its agent was ended")
	}
}

func TestAProcessLeftInTheAgentsGroupIsNoProof(t *testing.T) {
	cfg, d, agent, helperFile := startOrphanableHost(t, `sleep 600 & echo $! >"$2"; echo $$ >"$1"; wait`)
	helper := awaitPID(t, helperFile)
	t.Cleanup(func() { _ = syscall.Kill(helper, syscall.SIGKILL) })
	killHost(t, d.PID)
	if err := syscall.Kill(agent, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "agent exit", func() bool { return processalive.Exited(agent) })
	expectKilledWithAgent(t, cfg, false)
	if err := syscall.Kill(helper, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "helper exit", func() bool { return processGroupGone(agent) })
	expectKilledWithAgent(t, cfg, true)
}

// The number alone says nothing: the start decides whose process it is.
func TestTheAgentsNumberUsedAgainIsToldApartByItsStart(t *testing.T) {
	cfg, d, agent, _ := startOrphanableHost(t, outlivesItsHost)
	killHost(t, d.PID)
	killGroup(t, agent)
	stranger := exec.Command("sleep", "600")
	stranger.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := stranger.Start(); err != nil {
		t.Fatal(err)
	}
	pid := stranger.Process.Pid
	t.Cleanup(func() { _ = stranger.Process.Kill(); _ = stranger.Wait() })
	own := providerStartRecord(pid)
	boot, _, _ := strings.Cut(own, " ")
	for start, want := range map[string]bool{boot + " another start": true, own: false} {
		editDescriptor(t, cfg, func(descriptor map[string]any) {
			descriptor["providerPid"], descriptor["providerStart"] = pid, start
		})
		expectKilledWithAgent(t, cfg, want)
	}
	if !processalive.Alive(pid) {
		t.Fatal("the look ended a stranger")
	}
}

func TestARecordThatCannotTellIsNoProof(t *testing.T) {
	for name, edit := range map[string]func(map[string]any){
		"no agent process": func(d map[string]any) { delete(d, "providerPid") },
		"no agent start":   func(d map[string]any) { delete(d, "providerStart") },
		"half a start":     func(d map[string]any) { d["providerStart"] = "unknown" },
		"another host":     func(d map[string]any) { d["pid"] = 1 << 30 },
		"no longer read":   func(d map[string]any) { delete(d, "address") },
	} {
		t.Run(name, func(t *testing.T) {
			cfg, d, agent, _ := startOrphanableHost(t, outlivesItsHost)
			killHost(t, d.PID)
			killGroup(t, agent)
			editDescriptor(t, cfg, edit)
			expectKilledWithAgent(t, cfg, false)
		})
	}
	t.Run("never started", func(t *testing.T) {
		expectKilledWithAgent(t, Config{DataDir: t.TempDir(), SessionID: "never"}, false)
	})
}
