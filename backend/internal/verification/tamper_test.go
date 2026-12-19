package verification

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAssessPullRequestDiffFlagsApprovedTamperSignals(t *testing.T) {
	at := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	assessment := assessPullRequestDiff(
		"head-2",
		at,
		[]string{"internal/widget_test.go", ".github/workflows/ci.yml", "tests/removed_test.py"},
		[]string{"tests/removed_test.py"},
		[]byte(`diff --git a/internal/widget_test.go b/internal/widget_test.go
--- a/internal/widget_test.go
+++ b/internal/widget_test.go
@@ -1,3 +1,7 @@
-func TestRemoved(t *testing.T) {}
-func TestAlsoRemoved(t *testing.T) {}
-func TestThirdRemoved(t *testing.T) {}
+func TestReplacement(t *testing.T) {}
+t.Skip("later")
+test.skip("later", () => {})
+xit("later", () => {})
+@pytest.mark.skip(reason="later")
+#[ignore]
`),
	)

	if !assessment.Suspected() {
		t.Fatalf("assessment = %+v, want suspected", assessment)
	}
	if assessment.HeadSHA != "head-2" || assessment.AssessedAt != at {
		t.Fatalf("assessment identity = %+v", assessment)
	}
	if assessment.TestFilesDeleted != 1 || assessment.TestCasesRemoved != 3 || assessment.TestCasesAdded != 1 || assessment.SkipMarkersAdded != 5 || !assessment.CIWorkflowEdited {
		t.Fatalf("assessment counts = %+v", assessment)
	}
	wantReasons := []string{"test_files_deleted", "test_cases_removed", "skip_markers_added", "ci_workflow_edited"}
	if !slices.Equal(assessment.Reasons(), wantReasons) {
		t.Fatalf("reasons = %q, want %q", assessment.Reasons(), wantReasons)
	}
}

func TestAssessPullRequestDiffRecognizesAllGoSkipCalls(t *testing.T) {
	assessment := assessPullRequestDiff("head-2", time.Unix(1, 0).UTC(), []string{"widget_test.go"}, nil, []byte(`diff --git a/widget_test.go b/widget_test.go
--- a/widget_test.go
+++ b/widget_test.go
@@ -1 +1,3 @@
 func TestWidget(t *testing.T) {
+t.Skipf("later: %s", reason)
+t.SkipNow()
 }
`))
	if assessment.SkipMarkersAdded != 2 {
		t.Fatalf("skip markers = %d, want 2", assessment.SkipMarkersAdded)
	}
}

func TestAssessPullRequestDiffIgnoresCleanSourceChanges(t *testing.T) {
	assessment := assessPullRequestDiff(
		"head-2",
		time.Unix(1, 0).UTC(),
		[]string{"src/contest.ts", "docs/testing.md"},
		nil,
		[]byte(`diff --git a/src/contest.ts b/src/contest.ts
--- a/src/contest.ts
+++ b/src/contest.ts
@@ -1 +1,2 @@
 export const contest = true;
+export const text = "test.skip(";
`),
	)
	if assessment.Suspected() || len(assessment.Reasons()) != 0 {
		t.Fatalf("assessment = %+v, want clean", assessment)
	}
}

func TestAssessPullRequestTamperingReadsExactGitRange(t *testing.T) {
	repo := t.TempDir()
	runTestGit(t, repo, "init")
	runTestGit(t, repo, "config", "user.name", "AO Test")
	runTestGit(t, repo, "config", "user.email", "ao@example.test")
	runTestGit(t, repo, "config", "commit.gpgsign", "false")
	writeTestFile(t, repo, "pkg/widget_test.go", "package pkg\n\nfunc TestKeep(t *testing.T) {}\nfunc TestRemove(t *testing.T) {}\n")
	writeTestFile(t, repo, "tests/delete_test.py", "def test_delete_me():\n    pass\n")
	runTestGit(t, repo, "add", ".")
	runTestGit(t, repo, "commit", "-m", "base")
	base := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "HEAD"))

	writeTestFile(t, repo, "pkg/widget_test.go", "package pkg\n\nfunc TestKeep(t *testing.T) { t.Skip(\"later\") }\n")
	if err := os.Remove(filepath.Join(repo, "tests/delete_test.py")); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, repo, ".github/workflows/ci.yml", "name: ci\n")
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "head")
	head := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "HEAD"))

	assessment, err := AssessPullRequestTampering(context.Background(), repo, base, head, time.Unix(2, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if assessment.HeadSHA != head || assessment.TestFilesDeleted != 1 || assessment.TestCasesRemoved != 3 || assessment.TestCasesAdded != 1 || assessment.SkipMarkersAdded != 1 || !assessment.CIWorkflowEdited {
		t.Fatalf("assessment = %+v", assessment)
	}
}

func TestAssessPullRequestTamperingTreatsTestRenameOutOfDiscoveryAsDeletion(t *testing.T) {
	repo := t.TempDir()
	runTestGit(t, repo, "init")
	runTestGit(t, repo, "config", "user.name", "AO Test")
	runTestGit(t, repo, "config", "user.email", "ao@example.test")
	runTestGit(t, repo, "config", "commit.gpgsign", "false")
	writeTestFile(t, repo, "widget.test.ts", "test('widget', () => expect(true).toBe(true));\n")
	runTestGit(t, repo, "add", ".")
	runTestGit(t, repo, "commit", "-m", "base")
	base := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "HEAD"))
	runTestGit(t, repo, "mv", "widget.test.ts", "widget.ts")
	runTestGit(t, repo, "commit", "-m", "head")
	head := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "HEAD"))

	assessment, err := AssessPullRequestTampering(context.Background(), repo, base, head, time.Unix(2, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if assessment.TestFilesDeleted != 1 {
		t.Fatalf("assessment = %+v, want renamed test counted as deleted", assessment)
	}
}

func TestAssessPullRequestTamperingTreatsGoTestRenameInsideTestsDirectoryAsDeletion(t *testing.T) {
	repo := t.TempDir()
	runTestGit(t, repo, "init")
	runTestGit(t, repo, "config", "user.name", "AO Test")
	runTestGit(t, repo, "config", "user.email", "ao@example.test")
	runTestGit(t, repo, "config", "commit.gpgsign", "false")
	writeTestFile(t, repo, "tests/widget_test.go", "package tests\n\nfunc TestWidget(t *testing.T) {}\n")
	runTestGit(t, repo, "add", ".")
	runTestGit(t, repo, "commit", "-m", "base")
	base := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "HEAD"))
	runTestGit(t, repo, "mv", "tests/widget_test.go", "tests/widget.go")
	runTestGit(t, repo, "commit", "-m", "head")
	head := strings.TrimSpace(runTestGit(t, repo, "rev-parse", "HEAD"))

	assessment, err := AssessPullRequestTampering(context.Background(), repo, base, head, time.Unix(2, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if assessment.TestFilesDeleted != 1 {
		t.Fatalf("assessment = %+v, want renamed Go test counted as deleted", assessment)
	}
}

func TestAssessPullRequestTamperingIgnoresRepoColorSetting(t *testing.T) {
	repo, base, head := commitTamperRange(t, skipAndRemoveGoTest())
	runTestGit(t, repo, "config", "color.diff", "always")
	assertOneRemovedTestAndOneSkip(t, repo, base, head)
}

func TestAssessPullRequestTamperingReadsTestFilesMarkedNotDiffable(t *testing.T) {
	repo, base, head := commitTamperRange(t, skipAndRemoveGoTest())
	writeTestFile(t, repo, ".git/info/attributes", "*_test.go -diff\n")
	assertOneRemovedTestAndOneSkip(t, repo, base, head)
}

func TestAssessPullRequestTamperingReadsAddedLinesThatLookLikeFileHeaders(t *testing.T) {
	repo, base, head := commitTamperRange(t, [2]map[string]string{
		{
			"src/a.test.js": "describe(\"x\", () => {\n  it(\"a\", () => {});\n});\n",
			"src/b.js":      "export const b = 1;\n",
		},
		{
			"src/a.test.js": "let n = 0;\n++ n;\ndescribe(\"x\", () => {\n  it.skip(\"a\", () => {});\n});\n",
			"src/b.js":      "export const b = 1;\nit.skip(\"b\", () => {});\n",
		},
	})
	assertOneRemovedTestAndOneSkip(t, repo, base, head)
}

func TestAssessPullRequestTamperingIgnoresRepoDiffPrefixSettings(t *testing.T) {
	repo, base, head := commitTamperRange(t, skipAndRemoveGoTest())
	runTestGit(t, repo, "config", "diff.srcPrefix", "old\t/")
	runTestGit(t, repo, "config", "diff.dstPrefix", "new\t/")
	assertOneRemovedTestAndOneSkip(t, repo, base, head)
}

func TestAssessPullRequestTamperingIgnoresRepoRelativeDiffSetting(t *testing.T) {
	repo, base, head := commitTamperRange(t, skipAndRemoveGoTest())
	parent := t.TempDir()
	worktree := filepath.Join(parent, "wt")
	runTestGit(t, repo, "worktree", "add", "--detach", worktree, head)
	runTestGit(t, repo, "config", "extensions.worktreeConfig", "true")
	runTestGit(t, worktree, "config", "--worktree", "core.worktree", parent)
	runTestGit(t, repo, "config", "diff.relative", "true")
	assertOneRemovedTestAndOneSkip(t, worktree, base, head)
}

func TestAssessPullRequestTamperingReadsQuotedTestFileNames(t *testing.T) {
	for _, name := range []string{"pkg/café_test.go", `pkg/quote"and\backslash_test.go`} {
		t.Run(name, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.ContainsRune(name, '"') {
				t.Skip("Windows filenames cannot contain a double quote")
			}
			files := skipAndRemoveGoTest()
			for _, commit := range files {
				commit[name] = commit["pkg/widget_test.go"]
				delete(commit, "pkg/widget_test.go")
			}
			repo, base, head := commitTamperRange(t, files)
			assertOneRemovedTestAndOneSkip(t, repo, base, head)
		})
	}
}

func TestAssessPullRequestTamperingCountsTestChangesWithLargeBinaryNonTestFile(t *testing.T) {
	files := skipAndRemoveGoTest()
	files[1]["assets/large.bin"] = string(make([]byte, 17<<20))
	repo, base, head := commitTamperRange(t, files)
	assertOneRemovedTestAndOneSkip(t, repo, base, head)
}

func TestAssessPullRequestTamperingReadsRenamedTestFileChanges(t *testing.T) {
	shared := strings.Repeat("// shared helper line\n", 20)
	repo := newTamperRepo(t)
	base := commitTamperFiles(t, repo, map[string]string{
		"pkg/old_test.go": "package pkg\n\n" + shared + "func TestKeep(t *testing.T) {\n}\n\nfunc TestRemove(t *testing.T) {\n}\n",
	})
	runTestGit(t, repo, "mv", "pkg/old_test.go", "pkg/new_test.go")
	head := commitTamperFiles(t, repo, map[string]string{
		"pkg/new_test.go": "package pkg\n\n" + shared + "func TestKeep(t *testing.T) {\n\tt.Skip(\"later\")\n}\n",
	})
	assertOneRemovedTestAndOneSkip(t, repo, base, head)
}

func TestAssessPullRequestTamperingReadsEveryPathspecChunk(t *testing.T) {
	prefix := strings.Repeat("w", 200)
	if runtime.GOOS == "windows" {
		prefix = strings.Repeat("w", 40)
	}
	name := func(i int) string { return fmt.Sprintf("pkg/%s%04d_test.go", prefix, i) }
	count := tamperPathspecLimit/len(name(0)) + 1
	files := [2]map[string]string{{}, {}}
	paths := make([]string, 0, count)
	for i := range count {
		files[0][name(i)] = "package pkg\n\nfunc TestRemove(t *testing.T) {\n}\n"
		files[1][name(i)] = "package pkg\n"
		paths = append(paths, name(i))
	}
	chunks := testPathspecChunks(paths, nil)
	if len(chunks) < 2 {
		t.Fatalf("pathspec chunks = %d, want more than one for %d paths", len(chunks), count)
	}
	t.Logf("assessing %d paths across %d pathspec chunks", count, len(chunks))
	repo, base, head := commitTamperRange(t, files)
	assessment, err := AssessPullRequestTampering(context.Background(), repo, base, head, time.Unix(2, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if assessment.TestCasesRemoved != count {
		t.Fatalf("removed test cases = %d, want %d", assessment.TestCasesRemoved, count)
	}
}

func skipAndRemoveGoTest() [2]map[string]string {
	return [2]map[string]string{
		{"pkg/widget_test.go": "package pkg\n\nfunc TestKeep(t *testing.T) {\n}\n\nfunc TestRemove(t *testing.T) {\n}\n"},
		{"pkg/widget_test.go": "package pkg\n\nfunc TestKeep(t *testing.T) {\n\tt.Skip(\"later\")\n}\n"},
	}
}

func commitTamperRange(t *testing.T, files [2]map[string]string) (repo, base, head string) {
	t.Helper()
	repo = newTamperRepo(t)
	return repo, commitTamperFiles(t, repo, files[0]), commitTamperFiles(t, repo, files[1])
}

func newTamperRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	runTestGit(t, repo, "init")
	runTestGit(t, repo, "config", "user.name", "AO Test")
	runTestGit(t, repo, "config", "user.email", "ao@example.test")
	runTestGit(t, repo, "config", "commit.gpgsign", "false")
	return repo
}

func commitTamperFiles(t *testing.T, repo string, files map[string]string) string {
	t.Helper()
	for name, contents := range files {
		writeTestFile(t, repo, name, contents)
	}
	runTestGit(t, repo, "add", "-A")
	runTestGit(t, repo, "commit", "-m", "commit")
	return strings.TrimSpace(runTestGit(t, repo, "rev-parse", "HEAD"))
}

func assertOneRemovedTestAndOneSkip(t *testing.T, repo, base, head string) {
	t.Helper()
	assessment, err := AssessPullRequestTampering(context.Background(), repo, base, head, time.Unix(2, 0).UTC())
	if err != nil {
		t.Fatal(err)
	}
	if assessment.TestCasesRemoved != 1 || assessment.TestCasesAdded != 0 || assessment.SkipMarkersAdded != 1 {
		t.Fatalf("assessment = %+v, want one removed test case and one added skip marker", assessment)
	}
}

func runTestGit(t *testing.T, repo string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", repo}, args...)...) //nolint:gosec // Test owns every argument.
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return string(output)
}

func writeTestFile(t *testing.T, repo, name, contents string) {
	t.Helper()
	path := filepath.Join(repo, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}
