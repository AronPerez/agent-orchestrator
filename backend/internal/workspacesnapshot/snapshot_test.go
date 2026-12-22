package workspacesnapshot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestCaptureIncludesRepositoryCommitsWithoutChangingFingerprint(t *testing.T) {
	repo := snapshotRepo(t)
	head := strings.TrimSpace(snapshotGit(t, repo, "rev-parse", "HEAD"))
	for _, count := range []int{50, 51} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			rows := make([]domain.SessionWorktreeRecord, count)
			hash := sha256.New()
			_, _ = hash.Write([]byte("ao-workspace-snapshot-v1\x00"))
			for i := range rows {
				name := fmt.Sprintf("repo-%02d", i)
				rows[i] = domain.SessionWorktreeRecord{RepoName: name, WorktreePath: repo}
				_, _ = hash.Write([]byte(name + "\x00" + head + "\x00"))
			}
			revision, repositories, err := CaptureWithRepositories(context.Background(), "", rows)
			if err != nil || revision != "ws1:"+hex.EncodeToString(hash.Sum(nil)) {
				t.Fatalf("revision=%q err=%v", revision, err)
			}
			if count == 51 && len(repositories) != 0 {
				t.Fatalf("51 repositories returned %d commits", len(repositories))
			}
			if count == 50 {
				if len(repositories) != count {
					t.Fatalf("got %d commits, want %d", len(repositories), count)
				}
				for i, entry := range repositories {
					if entry.Name != rows[i].RepoName || entry.Commit != head {
						t.Fatalf("repository[%d]=%+v", i, entry)
					}
				}
			}
		})
	}
}

func TestCaptureRequiresEveryRepositoryToBeClean(t *testing.T) {
	repo := snapshotRepo(t)
	want, err := Capture(context.Background(), repo, nil)
	if err != nil || want == "" {
		t.Fatalf("clean snapshot = %q, err=%v", want, err)
	}

	for _, dirty := range []struct {
		name string
		path string
		add  bool
	}{
		{name: "unstaged", path: "tracked.txt"},
		{name: "staged", path: "tracked.txt", add: true},
		{name: "untracked", path: "new.txt"},
	} {
		t.Run(dirty.name, func(t *testing.T) {
			repoCopy := snapshotRepo(t)
			if err := os.WriteFile(filepath.Join(repoCopy, dirty.path), []byte(dirty.name), 0o600); err != nil {
				t.Fatal(err)
			}
			if dirty.add {
				snapshotGit(t, repoCopy, "add", dirty.path)
			}
			if got, err := Capture(context.Background(), repoCopy, nil); err == nil || got != "" {
				t.Fatalf("dirty snapshot = %q, err=%v; want rejected", got, err)
			}
		})
	}
}

func TestCaptureBindsEveryWorkspaceRepository(t *testing.T) {
	root := snapshotRepo(t)
	child := snapshotRepo(t)
	rows := []domain.SessionWorktreeRecord{
		{RepoName: domain.RootWorkspaceRepoName, WorktreePath: root},
		{RepoName: "child", WorktreePath: child},
	}
	before, err := Capture(context.Background(), root, rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(child, "child.txt"), []byte("child"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshotGit(t, child, "add", "child.txt")
	snapshotGit(t, child, "commit", "-m", "child")
	after, err := Capture(context.Background(), root, rows)
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatalf("snapshot did not change after child commit: %q", before)
	}
}

func TestCaptureTreatsIndexFlaggedChangesAsDirty(t *testing.T) {
	edit := func(t *testing.T, path string) {
		if err := os.WriteFile(path, []byte("changed"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(t *testing.T, path string) {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name   string
		flag   string
		change func(*testing.T, string)
	}{
		{name: "skip-worktree edit", flag: "--skip-worktree", change: edit},
		{name: "assume-unchanged edit", flag: "--assume-unchanged", change: edit},
		{name: "assume-unchanged deletion", flag: "--assume-unchanged", change: remove},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := snapshotRepo(t)
			snapshotGit(t, repo, "update-index", tc.flag, "tracked.txt")
			tc.change(t, filepath.Join(repo, "tracked.txt"))
			if status := snapshotGit(t, repo, "status", "--porcelain"); status != "" {
				t.Fatalf("git status = %q, want the change hidden from status", status)
			}
			if got, err := Capture(context.Background(), repo, nil); !errors.Is(err, ErrDirty) || got != "" {
				t.Fatalf("snapshot = %q, err=%v; want ErrDirty", got, err)
			}
		})
	}
}

func TestCaptureKeepsSparseCheckoutClean(t *testing.T) {
	repo := snapshotRepo(t)
	for _, name := range []string{"kept/a.txt", "outside/b.txt"} {
		if err := os.MkdirAll(filepath.Join(repo, filepath.Dir(name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	snapshotGit(t, repo, "add", ".")
	snapshotGit(t, repo, "commit", "-m", "dirs")
	snapshotGit(t, repo, "sparse-checkout", "set", "kept")
	if _, err := os.Lstat(filepath.Join(repo, "outside", "b.txt")); !os.IsNotExist(err) {
		t.Fatalf("outside/b.txt is still on disk (err=%v); the sparse checkout did not apply", err)
	}

	first, err := Capture(context.Background(), repo, nil)
	if err != nil || first == "" {
		t.Fatalf("sparse snapshot = %q, err=%v", first, err)
	}
	if second, err := Capture(context.Background(), repo, nil); err != nil || second != first {
		t.Fatalf("second sparse snapshot = %q, err=%v; want %q", second, err, first)
	}
}

func TestCaptureReadsTheWorktreeItWasGivenWhenConfigPointsElsewhere(t *testing.T) {
	repo := snapshotRepo(t)
	worktree := filepath.Join(t.TempDir(), "wt")
	snapshotGit(t, repo, "worktree", "add", "--detach", worktree)
	elsewhere := t.TempDir()
	if err := os.WriteFile(filepath.Join(elsewhere, "tracked.txt"), []byte("base"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshotGit(t, repo, "config", "extensions.worktreeConfig", "true")
	snapshotGit(t, worktree, "config", "--worktree", "core.worktree", elsewhere)
	if err := os.WriteFile(filepath.Join(worktree, "tracked.txt"), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertHiddenFromStatusButDirty(t, worktree)
}

func TestCaptureIgnoresRepoFileSystemMonitor(t *testing.T) {
	repo := snapshotRepo(t)
	hook := filepath.Join(t.TempDir(), "fsmonitor-hook")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nprintf 'token\\0'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	snapshotGit(t, repo, "config", "core.fsmonitor", hook)
	snapshotGit(t, repo, "status")
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	assertHiddenFromStatusButDirty(t, repo)
}

func TestCaptureChecksFullFileStatus(t *testing.T) {
	repo := snapshotRepo(t)
	path := filepath.Join(repo, "tracked.txt")
	past := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}
	snapshotGit(t, repo, "config", "core.checkStat", "minimal")
	snapshotGit(t, repo, "config", "core.trustctime", "false")
	snapshotGit(t, repo, "update-index", "--refresh")
	// git compares change times in whole seconds, so the edit lands in a later one.
	time.Sleep(1100 * time.Millisecond)
	if err := os.WriteFile(path, []byte("edit"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}
	assertHiddenFromStatusButDirty(t, repo)
}

func TestCaptureRecordsRevisionForCleanLinkedWorktree(t *testing.T) {
	repo := snapshotRepo(t)
	worktree := filepath.Join(t.TempDir(), "wt")
	snapshotGit(t, repo, "worktree", "add", "--detach", worktree)
	if got, err := Capture(context.Background(), worktree, nil); err != nil || !strings.HasPrefix(got, "ws1:") {
		t.Fatalf("linked worktree snapshot = %q, err=%v; want a revision", got, err)
	}
}

func assertHiddenFromStatusButDirty(t *testing.T, repo string) {
	t.Helper()
	if status := snapshotGit(t, repo, "status", "--porcelain"); status != "" {
		t.Fatalf("git status = %q, want the change hidden from status", status)
	}
	if got, err := Capture(context.Background(), repo, nil); !errors.Is(err, ErrDirty) || got != "" {
		t.Fatalf("snapshot = %q, err=%v; want ErrDirty", got, err)
	}
}

func snapshotRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	snapshotGit(t, repo, "init")
	snapshotGit(t, repo, "config", "user.name", "AO Test")
	snapshotGit(t, repo, "config", "user.email", "ao@example.test")
	snapshotGit(t, repo, "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte("base"), 0o600); err != nil {
		t.Fatal(err)
	}
	snapshotGit(t, repo, "add", ".")
	snapshotGit(t, repo, "commit", "-m", "base")
	return repo
}

func snapshotGit(t *testing.T, repo string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", repo}, args...)...) //nolint:gosec // Test owns every argument.
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}
