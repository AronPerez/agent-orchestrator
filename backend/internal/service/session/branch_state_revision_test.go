package session

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/workspacesnapshot"
)

func workspaceRevision(t *testing.T, root string, rows []domain.SessionWorktreeRecord) string {
	t.Helper()
	revision, err := workspacesnapshot.Capture(context.Background(), root, rows)
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

func TestReconcileWorkspaceBranchStateTracksAllReposAndFailsClosedWhenDirty(t *testing.T) {
	root := newWorkspaceRepo(t)
	child := newWorkspaceRepo(t)
	st := &branchStateStore{fakeStore: newFakeStore()}
	st.projects["p"] = domain.ProjectRecord{ID: "p", Kind: domain.ProjectKindWorkspace, Path: root, Config: domain.ProjectConfig{Verify: []string{"go test ./..."}}}
	st.sessions["s1"] = domain.SessionRecord{ID: "s1", ProjectID: "p", Metadata: domain.SessionMetadata{WorkspacePath: root}}
	rows := []domain.SessionWorktreeRecord{
		{SessionID: "s1", RepoName: domain.RootWorkspaceRepoName, WorktreePath: root},
		{SessionID: "s1", RepoName: "child", WorktreePath: child},
	}
	st.worktrees["s1"] = rows

	if err := (&Service{store: st}).ReconcileSessionBranchState(context.Background(), "s1"); err != nil {
		t.Fatal(err)
	}
	want := workspaceRevision(t, root, rows)
	if got := st.sessions["s1"].BranchState; got == nil || got.WorkspaceRevision != want || got.Head != "" {
		t.Fatalf("workspace branch state = %+v, want revision %q", got, want)
	}

	writeWorkspaceFile(t, child, "dirty.txt", "dirty\n")
	if err := (&Service{store: st}).ReconcileSessionBranchState(context.Background(), "s1"); err != nil {
		t.Fatal(err)
	}
	if got := st.sessions["s1"].BranchState; got == nil || got.WorkspaceRevision != "" {
		t.Fatalf("dirty workspace branch state = %+v, want cleared revision", got)
	}
}

func TestReconcileBranchStateRecordsNoRevisionForSkipWorktreeEdit(t *testing.T) {
	root := newWorkspaceRepo(t)
	st := &branchStateStore{fakeStore: newFakeStore()}
	st.projects["p"] = domain.ProjectRecord{ID: "p", Path: root, Config: domain.ProjectConfig{Verify: []string{"go test ./..."}}}
	st.sessions["s1"] = domain.SessionRecord{ID: "s1", ProjectID: "p", Metadata: domain.SessionMetadata{WorkspacePath: root}}
	clean := workspaceRevision(t, root, nil)

	for _, step := range []struct {
		name   string
		hidden bool
		want   string
	}{
		{name: "clean", want: clean},
		{name: "hidden edit", hidden: true},
		{name: "clean again", want: clean},
	} {
		setSkipWorktreeEdit(t, root, step.hidden)
		if err := (&Service{store: st}).ReconcileSessionBranchState(context.Background(), "s1"); err != nil {
			t.Fatal(err)
		}
		if got := recordedRevision(st); got != step.want {
			t.Fatalf("%s: recorded revision = %q, want %q", step.name, got, step.want)
		}
	}
}

func TestReconcileBranchStateRecordsNoRevisionForSkipWorktreeEditOnceVerifyIsAdded(t *testing.T) {
	root := newWorkspaceRepo(t)
	st := &branchStateStore{fakeStore: newFakeStore()}
	st.projects["p"] = domain.ProjectRecord{ID: "p", Path: root}
	st.sessions["s1"] = domain.SessionRecord{ID: "s1", ProjectID: "p", Metadata: domain.SessionMetadata{WorkspacePath: root}}
	clean := workspaceRevision(t, root, nil)
	setSkipWorktreeEdit(t, root, true)

	for _, step := range []struct {
		name   string
		verify []string
		hidden bool
		want   string
	}{
		{name: "no verify commands", hidden: true},
		{name: "verify added with hidden edit", verify: []string{"go test ./..."}, hidden: true},
		{name: "verify added and clean", verify: []string{"go test ./..."}, want: clean},
	} {
		project := st.projects["p"]
		project.Config.Verify = step.verify
		st.projects["p"] = project
		setSkipWorktreeEdit(t, root, step.hidden)
		if err := (&Service{store: st}).ReconcileSessionBranchState(context.Background(), "s1"); err != nil {
			t.Fatal(err)
		}
		if got := recordedRevision(st); got != step.want {
			t.Fatalf("%s: recorded revision = %q, want %q", step.name, got, step.want)
		}
	}
}

func setSkipWorktreeEdit(t *testing.T, root string, hidden bool) {
	t.Helper()
	if hidden {
		runGit(t, root, "update-index", "--skip-worktree", "README.md")
		writeWorkspaceFile(t, root, "README.md", "changed\n")
		return
	}
	writeWorkspaceFile(t, root, "README.md", "hello\n")
	runGit(t, root, "update-index", "--no-skip-worktree", "README.md")
}

func recordedRevision(st *branchStateStore) string {
	if state := st.sessions["s1"].BranchState; state != nil {
		return state.WorkspaceRevision
	}
	return ""
}

// Only verification reads the workspace revision, and taking it runs git in
// every worktree on each branch-state round, so a project without verify
// commands records none. A project with them records the same revision as
// before.
func TestReconcileBranchStateRecordsTheRevisionOnlyForProjectsThatVerify(t *testing.T) {
	for _, tc := range []struct {
		name   string
		kind   domain.ProjectKind
		verify []string
	}{
		{name: "single repo without verify commands"},
		{name: "single repo with verify commands", verify: []string{"go test ./..."}},
		{name: "workspace without verify commands", kind: domain.ProjectKindWorkspace},
		{name: "workspace with verify commands", kind: domain.ProjectKindWorkspace, verify: []string{"go test ./..."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newWorkspaceRepo(t)
			st := &branchStateStore{fakeStore: newFakeStore()}
			st.projects["p"] = domain.ProjectRecord{ID: "p", Kind: tc.kind, Path: root, Config: domain.ProjectConfig{Verify: tc.verify}}
			st.sessions["s1"] = domain.SessionRecord{ID: "s1", ProjectID: "p", Metadata: domain.SessionMetadata{WorkspacePath: root}}
			var rows []domain.SessionWorktreeRecord
			if tc.kind == domain.ProjectKindWorkspace {
				rows = []domain.SessionWorktreeRecord{
					{SessionID: "s1", RepoName: domain.RootWorkspaceRepoName, WorktreePath: root},
					{SessionID: "s1", RepoName: "child", WorktreePath: newWorkspaceRepo(t)},
				}
				st.worktrees["s1"] = rows
			}

			if err := (&Service{store: st}).ReconcileSessionBranchState(context.Background(), "s1"); err != nil {
				t.Fatal(err)
			}
			got := ""
			if state := st.sessions["s1"].BranchState; state != nil {
				got = state.WorkspaceRevision
			}
			want := ""
			if len(tc.verify) > 0 {
				if want = workspaceRevision(t, root, rows); want == "" {
					t.Fatal("a clean workspace has no revision; the test setup is wrong")
				}
			}
			if got != want {
				t.Fatalf("recorded revision = %q, want %q", got, want)
			}
		})
	}
}
