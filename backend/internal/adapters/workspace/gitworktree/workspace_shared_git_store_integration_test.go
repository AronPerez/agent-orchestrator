package gitworktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func TestWorkspaceIntegrationRejectsSharedGitStoreBeforeBranchOrRemoteWork(t *testing.T) {
	git := requireGit(t)
	tmp := t.TempDir()
	root := setupOriginClone(t, git, filepath.Join(tmp, "root"))
	repo := setupOriginClone(t, git, filepath.Join(tmp, "child"))
	linked := filepath.Join(tmp, "linked")
	runGit(t, git, repo, "worktree", "add", "--detach", linked, "HEAD")
	ws, err := New(Options{Binary: git, ManagedRoot: filepath.Join(tmp, "managed"), RepoResolver: StaticRepoResolver{"proj": root}})
	if err != nil {
		t.Fatal(err)
	}
	var branchOrRemote atomic.Int32
	actual := ws.run
	ws.run = func(ctx context.Context, binary string, args ...string) ([]byte, error) {
		for i, arg := range args {
			switch {
			case arg == "fetch" || arg == "ls-remote" || arg == "check-ref-format":
				branchOrRemote.Add(1)
			case arg == "worktree" && i+1 < len(args) && args[i+1] == "add":
				branchOrRemote.Add(1)
			}
		}
		return actual(ctx, binary, args...)
	}
	for _, cfg := range []ports.WorkspaceProjectConfig{
		{
			ProjectID: "proj", SessionID: "shared-children", Kind: domain.KindWorker,
			Branch: "ao/shared-children", RootRepoPath: root,
			Repos: []ports.WorkspaceProjectRepoConfig{
				{Name: "first", RelativePath: "a", RepoPath: repo},
				{Name: "second", RelativePath: "b", RepoPath: linked},
			},
		},
		{
			ProjectID: "proj", SessionID: "shared-root", Kind: domain.KindWorker,
			Branch: "ao/shared-root", RootRepoPath: repo,
			Repos: []ports.WorkspaceProjectRepoConfig{
				{Name: "linked", RelativePath: "b", RepoPath: linked},
			},
		},
	} {
		branchOrRemote.Store(0)
		_, err := ws.CreateWorkspaceProject(context.Background(), cfg)
		if err == nil || !strings.Contains(err.Error(), "share a Git common directory") {
			t.Fatalf("shared store: got %v, want explicit common-directory error", err)
		}
		if n := branchOrRemote.Load(); n != 0 {
			t.Fatalf("invalid project performed %d branch/remote/checkout operations", n)
		}
		for _, source := range []string{root, repo, linked} {
			if got := gitOutput(t, git, source, "branch", "--list", cfg.Branch); got != "" {
				t.Fatalf("invalid project left a session branch: %q", got)
			}
		}
	}
}

func TestWorkspaceIntegrationIndependentGitStoresStillResolveInParallel(t *testing.T) {
	git := requireGit(t)
	tmp := t.TempDir()
	root := setupOriginClone(t, git, filepath.Join(tmp, "root"))
	child := setupOriginClone(t, git, filepath.Join(tmp, "child"))
	ws, err := New(Options{Binary: git, ManagedRoot: filepath.Join(tmp, "managed"), RepoResolver: StaticRepoResolver{"proj": root}})
	if err != nil {
		t.Fatal(err)
	}
	actual := ws.run
	var arrived atomic.Int32
	gate := make(chan struct{})
	ws.run = func(ctx context.Context, binary string, args ...string) ([]byte, error) {
		if len(args) >= 3 && args[0] == "-C" && args[2] == "fetch" {
			if arrived.Add(1) == 2 {
				close(gate)
			}
			select {
			case <-gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return actual(ctx, binary, args...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	info, err := ws.CreateWorkspaceProject(ctx, ports.WorkspaceProjectConfig{
		ProjectID: "proj", SessionID: "independent-stores", Kind: domain.KindWorker,
		Branch: "ao/independent-stores", RootRepoPath: root, BaseBranch: "main",
		Repos: []ports.WorkspaceProjectRepoConfig{{Name: "child", RelativePath: "child", RepoPath: child, BaseBranch: "main"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.DestroyWorkspaceProject(context.Background(), info) })
	if arrived.Load() != 2 || len(info.Worktrees) != 2 {
		t.Fatalf("independent fetches=%d, worktrees=%d, want 2 each", arrived.Load(), len(info.Worktrees))
	}
}

func TestWorkspaceIntegrationUnknownGitStoreIdentityKeepsOperationsSerial(t *testing.T) {
	git := requireGit(t)
	tmp := t.TempDir()
	root := setupOriginClone(t, git, filepath.Join(tmp, "root"))
	child := setupOriginClone(t, git, filepath.Join(tmp, "child"))
	ws, err := New(Options{Binary: git, ManagedRoot: filepath.Join(tmp, "managed"), RepoResolver: StaticRepoResolver{"proj": root}})
	if err != nil {
		t.Fatal(err)
	}
	actual := ws.run
	ws.run = func(ctx context.Context, binary string, args ...string) ([]byte, error) {
		if len(args) == 4 && args[0] == "-C" && args[1] == child && args[2] == "rev-parse" && args[3] == "--git-common-dir" {
			return nil, errors.New("synthetic unavailable identity")
		}
		return actual(ctx, binary, args...)
	}
	parallel, err := ws.workspaceProjectGitParallelism(context.Background(), []workspaceProjectRepo{{name: "root", repoPath: root}, {name: "child", repoPath: child}})
	if err != nil || parallel {
		t.Fatalf("unknown identity: parallel=%t, err=%v, want serial fallback", parallel, err)
	}
	var order []int
	workspaceProjectGitRun(3, parallel, func(i int) { order = append(order, i) })
	if len(order) != 3 || order[0] != 0 || order[1] != 1 || order[2] != 2 {
		t.Fatalf("serial order = %v", order)
	}
}

func TestWorkspaceIntegrationGitCommonDirectoryPreservesPathWhitespace(t *testing.T) {
	git := requireGit(t)
	tmp := t.TempDir()
	plain := filepath.Join(tmp, "store")
	spaced := plain + " "
	first := filepath.Join(tmp, "first")
	second := filepath.Join(tmp, "second")
	for _, dir := range []string{first, second} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, git, first, "init", "--separate-git-dir", plain)
	runGit(t, git, second, "init", "--separate-git-dir", spaced)
	ws, err := New(Options{Binary: git, ManagedRoot: filepath.Join(tmp, "managed"), RepoResolver: StaticRepoResolver{"proj": first}})
	if err != nil {
		t.Fatal(err)
	}
	repos := []workspaceProjectRepo{{name: "plain", repoPath: first}, {name: "spaced", repoPath: second}}
	parallel, err := ws.workspaceProjectGitParallelism(context.Background(), repos)
	if err != nil || !parallel {
		t.Fatalf("distinct stores with trailing whitespace: parallel=%t, err=%v", parallel, err)
	}
	actual := ws.run
	ws.run = func(ctx context.Context, binary string, args ...string) ([]byte, error) {
		out, err := actual(ctx, binary, args...)
		if len(args) == 4 && args[1] == second && args[2] == "rev-parse" && args[3] == "--git-common-dir" {
			return append([]byte("warning: ambiguous identity\n"), out...), err
		}
		return out, err
	}
	parallel, err = ws.workspaceProjectGitParallelism(context.Background(), repos)
	if err != nil || parallel {
		t.Fatalf("ambiguous output: parallel=%t, err=%v, want serial fallback", parallel, err)
	}
}
