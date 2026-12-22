package workspacesnapshot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	aoprocess "github.com/aoagents/agent-orchestrator/backend/internal/process"
)

// ErrDirty means at least one repository contains staged, unstaged, or
// untracked work. A dirty workspace has no revision that a completed
// verification can safely describe.
var ErrDirty = errors.New("workspace snapshot: repository has uncommitted changes")

type repository struct {
	name string
	path string
}

// Capture returns a deterministic identity for the exact committed state of
// every repository in a session workspace. It fails closed when any repository
// cannot be read or is dirty.
func Capture(ctx context.Context, root string, rows []domain.SessionWorktreeRecord) (string, error) {
	revision, _, err := CaptureWithRepositories(ctx, root, rows)
	return revision, err
}

// CaptureWithRepositories also returns the commits used to make the identity.
func CaptureWithRepositories(ctx context.Context, root string, rows []domain.SessionWorktreeRecord) (string, []domain.WorkspaceRepositoryCommit, error) {
	repositories := snapshotRepositories(root, rows)
	if len(repositories) == 0 {
		return "", nil, errors.New("workspace snapshot: repository path is required")
	}

	var commits []domain.WorkspaceRepositoryCommit
	if len(repositories) <= 50 {
		commits = make([]domain.WorkspaceRepositoryCommit, 0, len(repositories))
	}
	hash := sha256.New()
	_, _ = hash.Write([]byte("ao-workspace-snapshot-v1\x00"))
	for _, repo := range repositories {
		head, err := gitOutput(ctx, repo.path, "rev-parse", "--verify", "HEAD")
		if err != nil {
			return "", nil, fmt.Errorf("workspace snapshot: read %s HEAD: %w", repo.name, err)
		}
		status, err := gitOutput(ctx, repo.path, "status", "--porcelain=v1", "-z", "--untracked-files=all", "--ignore-submodules=none")
		if err != nil {
			return "", nil, fmt.Errorf("workspace snapshot: read %s status: %w", repo.name, err)
		}
		if len(status) != 0 {
			return "", nil, fmt.Errorf("%w: %s", ErrDirty, repo.name)
		}
		flagged, err := hasIndexFlaggedChanges(ctx, repo.path)
		if err != nil {
			return "", nil, fmt.Errorf("workspace snapshot: read %s index flags: %w", repo.name, err)
		}
		if flagged {
			return "", nil, fmt.Errorf("%w: %s", ErrDirty, repo.name)
		}
		_, _ = hash.Write([]byte(repo.name))
		_, _ = hash.Write([]byte{0})
		commit := strings.TrimSpace(string(head))
		_, _ = hash.Write([]byte(commit))
		_, _ = hash.Write([]byte{0})
		if commits != nil {
			commits = append(commits, domain.WorkspaceRepositoryCommit{Name: repo.name, Commit: commit})
		}
	}
	return "ws1:" + hex.EncodeToString(hash.Sum(nil)), commits, nil
}

func hasIndexFlaggedChanges(ctx context.Context, repo string) (bool, error) {
	out, err := gitOutput(ctx, repo, "ls-files", "-v", "-z")
	if err != nil {
		return false, err
	}
	for _, entry := range strings.Split(string(out), "\x00") {
		if len(entry) < 3 {
			continue
		}
		switch tag := entry[0]; {
		case tag >= 'a' && tag <= 'z':
			return true, nil
		case tag == 'S':
			// A sparse checkout flags files it leaves off disk the same way.
			if _, err := os.Lstat(filepath.Join(repo, entry[2:])); err == nil {
				return true, nil
			}
		}
	}
	return false, nil
}

func snapshotRepositories(root string, rows []domain.SessionWorktreeRecord) []repository {
	// Every path must be a worktree top, because gitOutput passes it as --work-tree.
	root = strings.TrimSpace(root)
	byName := make(map[string]repository, len(rows)+1)
	for _, row := range rows {
		name := strings.TrimSpace(row.RepoName)
		path := strings.TrimSpace(row.WorktreePath)
		if name == "" || path == "" {
			continue
		}
		byName[name] = repository{name: name, path: filepath.Clean(path)}
	}
	if root != "" {
		if _, ok := byName[domain.RootWorkspaceRepoName]; !ok {
			byName[domain.RootWorkspaceRepoName] = repository{name: domain.RootWorkspaceRepoName, path: filepath.Clean(root)}
		}
	}
	repositories := make([]repository, 0, len(byName))
	for _, repo := range byName {
		repositories = append(repositories, repo)
	}
	sort.Slice(repositories, func(i, j int) bool { return repositories[i].name < repositories[j].name })
	return repositories
}

func gitOutput(ctx context.Context, repo string, args ...string) ([]byte, error) {
	repo, err := filepath.Abs(repo)
	if err != nil {
		return nil, err
	}
	cmdArgs := append([]string{"-C", repo, "--work-tree=" + repo, "-c", "core.fsmonitor=false", "-c", "core.checkStat=default", "-c", "core.trustctime=true"}, args...)
	cmd := aoprocess.CommandContext(ctx, "git", cmdArgs...)
	aoprocess.ConfigureTreeCancellation(cmd)
	cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0", "GIT_PAGER=cat")
	output, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	return output, nil
}
