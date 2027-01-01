//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/runtime/conpty"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/workspace/gitworktree"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

// importLab imports a moved session with the real service, manager, store,
// worktrees and terminal hosts. Its agent outlives a killed host.
type importLab struct {
	t                     *testing.T
	store                 *importStore
	dir, repo, tip, agent string
	workspace             ports.Workspace
	host, supervisor      int
	// started runs once the agent runs and before anything recorded it. Its error
	// is the agent's, as when it cannot be set up through its terminal.
	started func() error
}

type importStore struct {
	*sqlite.Store
	lookedUp func()
}

func (s *importStore) GetSessionByClientRequestID(ctx context.Context, id string) (domain.SessionRecord, bool, error) {
	if hook := s.lookedUp; hook != nil {
		s.lookedUp = nil
		hook()
	}
	return s.Store.GetSessionByClientRequestID(ctx, id)
}

type importedAgent struct {
	ports.Agent
	lab *importLab
}

func (importedAgent) ExitDetectionMode() ports.AgentExitDetectionMode {
	return ports.AgentExitDetectionSupervisor
}
func (importedAgent) GetConfigSpec(context.Context) (ports.ConfigSpec, error) {
	return ports.ConfigSpec{}, nil
}
func (a importedAgent) GetLaunchCommand(context.Context, ports.LaunchConfig) ([]string, error) {
	f := a.lab.agent
	return []string{"/bin/sh", "-c", `trap "" HUP TERM; echo $$ > "` + f + `.tmp"; mv "` + f + `.tmp" "` + f + `"; exec sleep 60`}, nil
}
func (a importedAgent) InitializeTerminal(context.Context, ports.LaunchConfig, ports.AgentStartupTerminal) error {
	a.lab.findHost()
	return a.lab.started()
}
func (importedAgent) GetPromptDeliveryStrategy(context.Context, ports.LaunchConfig) (ports.PromptDeliveryStrategy, error) {
	return ports.PromptDeliveryInCommand, nil
}
func (importedAgent) GetAgentHooks(context.Context, ports.WorkspaceHookConfig) error { return nil }

type importedAgents struct{ agent importedAgent }

func (a importedAgents) Agent(domain.AgentHarness) (ports.Agent, bool) { return a.agent, true }

func newImportLab(t *testing.T) *importLab {
	t.Helper()
	setConfigEnv(t)
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	l := &importLab{t: t, store: &importStore{Store: sqlitetest.MustOpen(t)}, dir: dir, repo: filepath.Join(dir, "repo"), agent: filepath.Join(dir, "agent")}
	git := func(in string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", in, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	origin, source := filepath.Join(dir, "origin.git"), filepath.Join(dir, "source")
	git(dir, "init", "-q", "--bare", "-b", "main", origin)
	git(dir, "init", "-q", "-b", "main", source)
	git(source, "commit", "-q", "--allow-empty", "-m", "seed")
	git(source, "push", "-q", origin, "main")
	git(source, "switch", "-q", "-c", "feat/move")
	git(source, "commit", "-q", "--allow-empty", "-m", "work")
	git(source, "push", "-q", origin, "feat/move")
	git(dir, "clone", "-q", origin, l.repo)
	l.tip = git(source, "rev-parse", "HEAD")
	if err := l.store.UpsertProject(context.Background(), domain.ProjectRecord{
		ID: "mer", Path: l.repo, RepoOriginURL: "https://github.com/acme/app", RegisteredAt: time.Now(),
		Config: domain.ProjectConfig{Worker: domain.RoleOverride{Harness: domain.HarnessClaudeCode}},
	}); err != nil {
		t.Fatal(err)
	}
	var err error
	if l.workspace, err = gitworktree.New(gitworktree.Options{
		ManagedRoot: filepath.Join(dir, "worktrees"), RepoResolver: gitworktree.StaticRepoResolver{"mer": l.repo},
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		conpty.New(conpty.Options{})
		for _, pid := range []int{readPID(l.agent), l.host} {
			if pid != 0 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	return l
}

// daemon is a service started on the lab's files, as after a restart.
func (l *importLab) daemon() (*sessionsvc.Service, *sessionmanager.Manager) {
	manager := sessionmanager.New(sessionmanager.Deps{
		Runtime: conpty.New(conpty.Options{RunFilePath: filepath.Join(l.dir, "running.json")}),
		Agents:  importedAgents{importedAgent{lab: l}},
		Store:   l.store, Workspace: l.workspace, Lifecycle: lifecycle.New(l.store, nil), DataDir: l.dir,
		Executable: func() (string, error) { return os.Args[0], nil },
	})
	return sessionsvc.NewWithDeps(sessionsvc.Deps{Manager: manager, Store: l.store}), manager
}

func (l *importLab) importMove(svc *sessionsvc.Service) error {
	_, err := svc.ImportMove(context.Background(), sessionsvc.MoveImportInput{ProjectID: "mer", MoveID: "m-1", HandoffNote: "NOTE", Manifest: sessionsvc.MoveManifest{
		RepoKey: "github.com/acme/app", Branch: "feat/move", Tip: l.tip, Harness: domain.HarnessClaudeCode, SourceLabel: "Orchestrator Cloud",
	}})
	return err
}

func (l *importLab) agentRuns() bool { return processalive.Alive(readPID(l.agent)) }

// findHost waits for the agent, which its supervisor started, and that its host.
func (l *importLab) findHost() {
	l.t.Helper()
	waitFor(l.t, "the agent to start", func() bool { return readPID(l.agent) != 0 })
	var err error
	if l.supervisor, err = syscall.Getpgid(readPID(l.agent)); err != nil {
		l.t.Fatal(err)
	}
	out, err := exec.Command("ps", "-o", "ppid=", "-p", strconv.Itoa(l.supervisor)).Output()
	if l.host, _ = strconv.Atoi(strings.TrimSpace(string(out))); err != nil || l.host <= 1 {
		l.t.Fatalf("the supervisor's host is %q, %v", out, err)
	}
}

// killHost ends the agent's terminal host, and its supervisor too if asked.
func (l *importLab) killHost(supervisorToo bool) {
	l.t.Helper()
	pids := []int{l.host}
	if supervisorToo {
		pids = append(pids, l.supervisor)
	}
	for _, pid := range pids {
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			l.t.Fatal(err)
		}
		waitFor(l.t, "a killed process to go", func() bool { return !processalive.Alive(pid) })
	}
}

func (l *importLab) requireGone(err error) {
	l.t.Helper()
	if host := processalive.Alive(l.host); err != nil || l.agentRuns() || host {
		l.t.Fatalf("cancel = %v with the agent running %t, its host %t, want both gone", err, l.agentRuns(), host)
	}
}

func (l *importLab) requireRefused(err error) {
	l.t.Helper()
	var refused *apierr.Error
	if !errors.As(err, &refused) || refused.Code != "MOVE_AGENT_RUNNING" {
		l.t.Fatalf("cancel = %v with the agent running %t, want MOVE_AGENT_RUNNING", err, l.agentRuns())
	}
}

// An import can fail after its agent started, here with a terminal host that was
// killed. Nothing else names that agent any more, so no later cancel could find it.
func TestFailedImportAnswersForItsAgent(t *testing.T) {
	for name, unprovable := range map[string]bool{"ends it": false, "keeps it for the cancel when it cannot": true} {
		t.Run(name, func(t *testing.T) {
			l := newImportLab(t)
			l.started = func() error { l.killHost(unprovable); return errors.New("the terminal is gone") }
			svc, _ := l.daemon()
			if err := l.importMove(svc); err == nil {
				t.Fatal("the import did not fail")
			}
			err := svc.CancelMoveHere(context.Background(), "m-1")
			if unprovable && l.agentRuns() {
				l.requireRefused(err)
				_ = syscall.Kill(readPID(l.agent), syscall.SIGKILL)
				waitFor(t, "the agent to go", func() bool { return !l.agentRuns() })
				err = svc.CancelMoveHere(context.Background(), "m-1")
			}
			l.requireGone(err)
		})
	}
}

// Any other start that fails takes the agent to have ended with its host.
func TestFailedStartOutsideAMoveLeavesAnAgentItsHostLost(t *testing.T) {
	l := newImportLab(t)
	l.started = func() error { l.killHost(false); return errors.New("the terminal is gone") }
	_, manager := l.daemon()
	if _, _, _, err := manager.Spawn(context.Background(), ports.SpawnConfig{ProjectID: "mer", Kind: domain.KindWorker, Prompt: "do it"}); err == nil {
		t.Fatal("the start did not fail")
	}
	hosts, err := os.ReadFile(filepath.Join(l.dir, "windows-pty-hosts.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) || strings.Contains(string(hosts), "sessionId") || !l.agentRuns() {
		t.Fatalf("recorded hosts %s, %v, agent running %t, want none and the agent untouched", hosts, err, l.agentRuns())
	}
}

// A try that a stopped daemon left is found before a cancel is recorded, except
// while another try of the same import runs.
func TestCancelDuringARetryAnswersForTheFirstTrysAgent(t *testing.T) {
	for name, tc := range map[string]struct{ hostKilled, unprovable bool }{
		"its host lives": {}, "its host was killed": {hostKilled: true}, "cannot be told apart": {hostKilled: true, unprovable: true},
	} {
		t.Run(name, func(t *testing.T) {
			l := newImportLab(t)
			l.started = func() error { runtime.Goexit(); return nil } // The daemon stops here.
			svc, _ := l.daemon()
			stopped := make(chan struct{})
			go func() { defer close(stopped); _ = l.importMove(svc) }()
			<-stopped
			if tc.hostKilled {
				l.killHost(tc.unprovable)
			}
			svc, _ = l.daemon()
			cancelled := make(chan error, 1)
			l.store.lookedUp = func() {
				go func() { cancelled <- svc.CancelMoveHere(context.Background(), "m-1") }()
				waitFor(t, "the cancel to be recorded", func() bool {
					recorded, err := l.store.MoveCancelled(context.Background(), "m-1")
					return recorded && err == nil
				})
			}
			if err := l.importMove(svc); err == nil {
				t.Fatal("the retry started a second agent")
			}
			err := <-cancelled
			if tc.unprovable && l.agentRuns() {
				l.requireRefused(err)
				_ = syscall.Kill(readPID(l.agent), syscall.SIGKILL)
				waitFor(t, "the agent to go", func() bool { return !l.agentRuns() })
				err = svc.CancelMoveHere(context.Background(), "m-1")
			}
			l.requireGone(err)
		})
	}
}
