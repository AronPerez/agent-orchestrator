package report

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/claudecode"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/opencodev2"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/verification"
)

type fakeStore struct {
	session         domain.SessionRecord
	ok              bool
	project         domain.ProjectRecord
	projectOK       bool
	createErr       error
	created         domain.ReportRecord
	contractOutcome domain.SessionContractOutcome
	reports         []domain.ReportRecord
	byID            map[string]domain.ReportRecord
	insertions      int
	worktrees       []domain.SessionWorktreeRecord
	worktreesErr    error
	others          map[domain.SessionID]domain.SessionRecord
}

func (f *fakeStore) GetSession(_ context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	if other, found := f.others[id]; found || (f.others != nil && id != f.session.ID) {
		return other, found, nil
	}
	return f.session, f.ok, nil
}
func (f *fakeStore) GetProject(context.Context, string) (domain.ProjectRecord, bool, error) {
	return f.project, f.projectOK, nil
}
func (f *fakeStore) ListSessionWorktrees(context.Context, domain.SessionID) ([]domain.SessionWorktreeRecord, error) {
	return append([]domain.SessionWorktreeRecord(nil), f.worktrees...), f.worktreesErr
}
func (f *fakeStore) CreateReport(_ context.Context, r domain.ReportRecord) (domain.ReportRecord, error) {
	f.created = r
	return r, nil
}
func (f *fakeStore) CreateReportWithContractOutcome(_ context.Context, r domain.ReportRecord, outcome domain.SessionContractOutcome) (domain.ReportRecord, error) {
	f.created = r
	f.contractOutcome = outcome
	if f.createErr != nil {
		return domain.ReportRecord{}, f.createErr
	}
	return r, nil
}
func (f *fakeStore) CreateReportWithContractOutcomeOnce(_ context.Context, r domain.ReportRecord, outcome domain.SessionContractOutcome) (domain.ReportRecord, bool, error) {
	if f.byID == nil {
		f.byID = make(map[string]domain.ReportRecord)
	}
	if existing, ok := f.byID[r.ID]; ok {
		return existing, false, nil
	}
	f.byID[r.ID] = r
	f.created = r
	f.contractOutcome = outcome
	f.insertions++
	return r, true, nil
}

type fakeVerifier struct {
	requests []verification.Request
	results  []verification.Result
	errs     []error
}

func (f *fakeVerifier) Run(_ context.Context, request verification.Request) (verification.Result, error) {
	f.requests = append(f.requests, request)
	index := len(f.requests) - 1
	if index >= len(f.results) {
		return verification.Result{}, errors.New("unexpected verification run")
	}
	return f.results[index], f.errs[index]
}

type fakeEvidenceArtifacts struct {
	registered       []string
	unregistered     []string
	registerErr      error
	registerHook     func()
	unregisterErr    error
	unregisterCtxErr error
}

func (f *fakeEvidenceArtifacts) Register(_ context.Context, id domain.SessionID, reference string) error {
	f.registered = append(f.registered, string(id)+" "+reference)
	if f.registerHook != nil {
		f.registerHook()
	}
	return f.registerErr
}

func (f *fakeEvidenceArtifacts) Unregister(ctx context.Context, id domain.SessionID, reference string) error {
	f.unregistered = append(f.unregistered, string(id)+" "+reference)
	f.unregisterCtxErr = ctx.Err()
	return f.unregisterErr
}

func TestCreateDonePersistsVerificationEvidenceAndReturnsFailureOnce(t *testing.T) {
	dataDir := t.TempDir()
	artifactDir := filepath.Join(dataDir, "artifacts", "ao-7")
	started := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	deadline := started.Add(time.Hour)
	failed := verification.Result{
		Passed: false, FailedStep: 1, OutputTail: "FAIL expected green\n",
		StartedAt: started, CompletedAt: started.Add(2 * time.Second),
	}
	verifier := &fakeVerifier{results: []verification.Result{failed}, errs: []error{&verification.StepError{Step: 1, Cause: errors.New("exit status 1")}}}
	artifacts := &fakeEvidenceArtifacts{}
	st := &fakeStore{
		ok: true, projectOK: true,
		session: domain.SessionRecord{ID: "ao-7", ProjectID: "ao", Kind: domain.KindWorker, Goal: "ship it", TimeboxDeadlineAt: &deadline, Metadata: domain.SessionMetadata{WorkspacePath: "/work/ao", ArtifactDir: artifactDir}},
		project: domain.ProjectRecord{ID: "ao", Config: domain.ProjectConfig{Verify: []string{"go test ./..."}, Env: map[string]string{"CI": "true"}}},
	}
	svc := New(Deps{Store: st, Verifier: verifier, EvidenceArtifacts: artifacts, DataDir: dataDir, NewID: func() string { return "rpt_1" }, Now: func() time.Time { return started }})
	report, err := svc.Create(context.Background(), CreateInput{SessionID: "ao-7", State: domain.ReportDone, Note: "done"})
	if err != nil {
		t.Fatal(err)
	}
	if report.Verification == nil || report.Verification.State != domain.ReportVerificationFailed || report.Verification.OutputTail != failed.OutputTail {
		t.Fatalf("verification = %+v", report.Verification)
	}
	if st.contractOutcome != domain.SessionContractOutcomeNone {
		t.Fatalf("contract outcome = %q, want unsettled", st.contractOutcome)
	}
	if len(verifier.requests) != 1 || verifier.requests[0].ProjectID != "ao" || verifier.requests[0].WorkspacePath != "/work/ao" || verifier.requests[0].Env["CI"] != "true" {
		t.Fatalf("verification request = %+v", verifier.requests)
	}
	if len(report.Outputs) != 0 {
		t.Fatalf("verification changed caller outputs: %+v", report.Outputs)
	}
	if len(artifacts.registered) != 1 || artifacts.registered[0] != "ao-7 "+report.Verification.Evidence {
		t.Fatalf("registered = %q", artifacts.registered)
	}
	evidence, err := os.ReadFile(filepath.Join(artifactDir, filepath.FromSlash(report.Verification.Evidence)))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(evidence), "Verification: failed") || !strings.Contains(string(evidence), failed.OutputTail) || !strings.Contains(string(evidence), "exit status 1") {
		t.Fatalf("evidence = %q", evidence)
	}
}

func TestCreateDoneBindsPassingVerificationToRevisionAndInteraction(t *testing.T) {
	dataDir := t.TempDir()
	verifiedAt := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	interactionAt := verifiedAt.Add(-time.Minute)
	verifier := &fakeVerifier{results: []verification.Result{{Passed: true, StartedAt: verifiedAt, CompletedAt: verifiedAt.Add(time.Second)}}, errs: []error{nil}}
	st := &fakeStore{
		ok: true, projectOK: true,
		worktrees: []domain.SessionWorktreeRecord{{RepoName: "child", WorktreePath: "/work/ao/child"}},
		session: domain.SessionRecord{
			ID: "ao-7", ProjectID: "ao", Kind: domain.KindWorker,
			Metadata: domain.SessionMetadata{WorkspacePath: "/work/ao", LatestInteractionAt: interactionAt},
		},
		project: domain.ProjectRecord{ID: "ao", Config: domain.ProjectConfig{Verify: []string{"go test ./..."}}},
	}
	svc := New(Deps{
		Store: st, Verifier: verifier, EvidenceArtifacts: &fakeEvidenceArtifacts{}, DataDir: dataDir,
		NewID: func() string { return "rpt_1" }, Now: func() time.Time { return verifiedAt },
		WorkspaceSnapshot: func(_ context.Context, path string, rows []domain.SessionWorktreeRecord) (string, error) {
			if path != "/work/ao" {
				t.Fatalf("workspace path = %q", path)
			}
			if len(rows) != 1 || rows[0].RepoName != "child" {
				t.Fatalf("workspace rows = %+v", rows)
			}
			return "head-1", nil
		},
	})
	report, err := svc.Create(context.Background(), CreateInput{SessionID: "ao-7", State: domain.ReportDone, Note: "done"})
	if err != nil {
		t.Fatal(err)
	}
	if report.Verification == nil || report.Verification.WorkspaceRevision != "head-1" || !report.Verification.InteractionAt.Equal(interactionAt) {
		t.Fatalf("verification snapshot = %+v", report.Verification)
	}
}

func TestCreateDoneDoesNotBindVerificationWhenWorkspaceReposCannotBeListed(t *testing.T) {
	verifiedAt := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	st := &fakeStore{
		ok: true, projectOK: true, worktreesErr: errors.New("workspace rows unavailable"),
		session: domain.SessionRecord{ID: "ao-7", ProjectID: "ao", Kind: domain.KindWorker, Metadata: domain.SessionMetadata{WorkspacePath: "/work/ao"}},
		project: domain.ProjectRecord{ID: "ao", Config: domain.ProjectConfig{Verify: []string{"true"}}},
	}
	svc := New(Deps{
		Store: st, Verifier: &fakeVerifier{results: []verification.Result{{Passed: true}}, errs: []error{nil}},
		EvidenceArtifacts: &fakeEvidenceArtifacts{}, DataDir: t.TempDir(), NewID: func() string { return "rpt_1" },
		Now: func() time.Time { return verifiedAt },
		WorkspaceSnapshot: func(context.Context, string, []domain.SessionWorktreeRecord) (string, error) {
			t.Fatal("snapshot must not run without the complete repository list")
			return "", nil
		},
	})

	report, err := svc.Create(context.Background(), CreateInput{SessionID: "ao-7", State: domain.ReportDone, Note: "done"})
	if err != nil {
		t.Fatal(err)
	}
	if report.Verification == nil || report.Verification.State != domain.ReportVerificationPassed || report.Verification.WorkspaceRevision != "" {
		t.Fatalf("verification = %+v, want unbound pass", report.Verification)
	}
}

func TestCreateDoneDoesNotBindVerificationToSkipWorktreeEdit(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil { //nolint:gosec // Test owns every argument.
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, "tracked.txt"), []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git("init")
	git("config", "user.name", "AO Test")
	git("config", "user.email", "ao@example.test")
	git("config", "commit.gpgsign", "false")
	write("base")
	git("add", ".")
	git("commit", "-m", "base")

	verifiedAt := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	passed := verification.Result{Passed: true, StartedAt: verifiedAt, CompletedAt: verifiedAt}
	st := &fakeStore{
		ok: true, projectOK: true,
		session: domain.SessionRecord{ID: "ao-7", ProjectID: "ao", Kind: domain.KindWorker, Metadata: domain.SessionMetadata{WorkspacePath: repo}},
		project: domain.ProjectRecord{ID: "ao", Config: domain.ProjectConfig{Verify: []string{"true"}}},
	}
	ids := []string{"rpt_1", "rpt_2"}
	svc := New(Deps{
		Store: st, Verifier: &fakeVerifier{results: []verification.Result{passed, passed}, errs: []error{nil, nil}},
		EvidenceArtifacts: &fakeEvidenceArtifacts{}, DataDir: t.TempDir(),
		NewID: func() string { id := ids[0]; ids = ids[1:]; return id }, Now: func() time.Time { return verifiedAt },
	})

	for _, step := range []struct {
		name   string
		hidden bool
	}{
		{name: "clean"},
		{name: "skip-worktree edit", hidden: true},
	} {
		if step.hidden {
			git("update-index", "--skip-worktree", "tracked.txt")
			write("changed")
		}
		report, err := svc.Create(context.Background(), CreateInput{SessionID: "ao-7", State: domain.ReportDone, Note: "done"})
		if err != nil {
			t.Fatal(err)
		}
		if report.Verification == nil || report.Verification.State != domain.ReportVerificationPassed || (report.Verification.WorkspaceRevision == "") != step.hidden {
			t.Fatalf("%s: verification = %+v, want a passed run bound to a revision only when clean", step.name, report.Verification)
		}
	}
}

func TestCreateDoneRerunsVerificationAndPassSettlesContract(t *testing.T) {
	dataDir := t.TempDir()
	started := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	deadline := started.Add(time.Hour)
	passed := verification.Result{Passed: true, OutputTail: "ok\n", StartedAt: started, CompletedAt: started.Add(time.Second)}
	verifier := &fakeVerifier{results: []verification.Result{passed, passed}, errs: []error{nil, nil}}
	artifacts := &fakeEvidenceArtifacts{}
	st := &fakeStore{
		ok: true, projectOK: true,
		session: domain.SessionRecord{ID: "ao-7", ProjectID: "ao", Kind: domain.KindWorker, Goal: "ship it", TimeboxDeadlineAt: &deadline, Metadata: domain.SessionMetadata{WorkspacePath: "/work/ao"}},
		project: domain.ProjectRecord{ID: "ao", Config: domain.ProjectConfig{Verify: []string{"go test ./..."}}},
	}
	ids := []string{"rpt_1", "rpt_2"}
	svc := New(Deps{Store: st, Verifier: verifier, EvidenceArtifacts: artifacts, DataDir: dataDir, NewID: func() string { id := ids[0]; ids = ids[1:]; return id }, Now: func() time.Time { return started }})
	for i := 0; i < 2; i++ {
		report, err := svc.Create(context.Background(), CreateInput{SessionID: "ao-7", State: domain.ReportDone, Note: "done"})
		if err != nil || report.Verification == nil || report.Verification.State != domain.ReportVerificationPassed || report.Verification.OutputTail != "" {
			t.Fatalf("run %d: report=%+v err=%v", i+1, report, err)
		}
	}
	if len(verifier.requests) != 2 || len(artifacts.registered) != 2 {
		t.Fatalf("runs=%d registrations=%d", len(verifier.requests), len(artifacts.registered))
	}
	if st.contractOutcome != domain.SessionContractOutcomeMet {
		t.Fatalf("contract outcome = %q", st.contractOutcome)
	}
}

func TestCreateDoneCleansEvidenceWhenReportPersistenceFails(t *testing.T) {
	dataDir := t.TempDir()
	started := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	verifier := &fakeVerifier{results: []verification.Result{{Passed: true, StartedAt: started, CompletedAt: started}}, errs: []error{nil}}
	artifacts := &fakeEvidenceArtifacts{}
	st := &fakeStore{
		ok: true, projectOK: true, createErr: errors.New("db unavailable"),
		session: domain.SessionRecord{ID: "ao-7", ProjectID: "ao", Kind: domain.KindWorker, Metadata: domain.SessionMetadata{WorkspacePath: "/work/ao"}},
		project: domain.ProjectRecord{ID: "ao", Config: domain.ProjectConfig{Verify: []string{"true"}}},
	}
	_, err := New(Deps{Store: st, Verifier: verifier, EvidenceArtifacts: artifacts, DataDir: dataDir, NewID: func() string { return "rpt_1" }, Now: func() time.Time { return started }}).Create(context.Background(), CreateInput{SessionID: "ao-7", State: domain.ReportDone, Note: "done"})
	if !errors.Is(err, st.createErr) || len(artifacts.unregistered) != 1 {
		t.Fatalf("error=%v unregistered=%q", err, artifacts.unregistered)
	}
	path := filepath.Join(dataDir, "artifacts", "ao-7", "verification", "rpt_1.txt")
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("evidence remained after failed report: %v", statErr)
	}
}

func TestCreateDoneRollsBackCommittedRegistrationWhenRegisterReturnsAnError(t *testing.T) {
	dataDir := t.TempDir()
	started := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	verifier := &fakeVerifier{results: []verification.Result{{Passed: true, StartedAt: started, CompletedAt: started}}, errs: []error{nil}}
	ctx, cancel := context.WithCancel(context.Background())
	registerErr := errors.New("list registered artifacts: canceled")
	artifacts := &fakeEvidenceArtifacts{registerErr: registerErr, registerHook: cancel}
	st := &fakeStore{
		ok: true, projectOK: true,
		session: domain.SessionRecord{ID: "ao-7", ProjectID: "ao", Kind: domain.KindWorker, Metadata: domain.SessionMetadata{WorkspacePath: "/work/ao"}},
		project: domain.ProjectRecord{ID: "ao", Config: domain.ProjectConfig{Verify: []string{"true"}}},
	}

	_, err := New(Deps{
		Store: st, Verifier: verifier, EvidenceArtifacts: artifacts, DataDir: dataDir,
		NewID: func() string { return "rpt_1" }, Now: func() time.Time { return started },
	}).Create(ctx, CreateInput{SessionID: "ao-7", State: domain.ReportDone, Note: "done"})
	if !errors.Is(err, registerErr) {
		t.Fatalf("Create() error = %v, want registration error", err)
	}
	if got, want := artifacts.unregistered, []string{"ao-7 verification/rpt_1.txt"}; len(got) != 1 || got[0] != want[0] {
		t.Fatalf("unregistered = %q, want %q", got, want)
	}
	if artifacts.unregisterCtxErr != nil {
		t.Fatalf("Unregister() context error = %v, want uncancelled cleanup context", artifacts.unregisterCtxErr)
	}
	path := filepath.Join(dataDir, "artifacts", "ao-7", "verification", "rpt_1.txt")
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Fatalf("evidence remained after failed registration: %v", statErr)
	}
	if st.created.ID != "" {
		t.Fatalf("report persisted after failed registration: %+v", st.created)
	}
}

func TestCreateDoneRefusesVerificationEvidenceSymlinkEscape(t *testing.T) {
	dataDir := t.TempDir()
	artifactDir := filepath.Join(dataDir, "artifacts", "ao-7")
	outside := t.TempDir()
	if err := os.MkdirAll(artifactDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(artifactDir, "verification")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	started := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	verifier := &fakeVerifier{
		results: []verification.Result{{Passed: true, StartedAt: started, CompletedAt: started}},
		errs:    []error{nil},
	}
	artifacts := &fakeEvidenceArtifacts{}
	st := &fakeStore{
		ok: true, projectOK: true,
		session: domain.SessionRecord{
			ID: "ao-7", ProjectID: "ao", Kind: domain.KindWorker,
			Metadata: domain.SessionMetadata{WorkspacePath: "/work/ao", ArtifactDir: artifactDir},
		},
		project: domain.ProjectRecord{ID: "ao", Config: domain.ProjectConfig{Verify: []string{"true"}}},
	}

	_, err := New(Deps{
		Store: st, Verifier: verifier, EvidenceArtifacts: artifacts, DataDir: dataDir,
		NewID: func() string { return "rpt_1" }, Now: func() time.Time { return started },
	}).Create(context.Background(), CreateInput{SessionID: "ao-7", State: domain.ReportDone, Note: "done"})
	if err == nil {
		t.Fatal("Create succeeded through a symlinked verification directory")
	}
	if _, statErr := os.Stat(filepath.Join(outside, "rpt_1.txt")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("verification evidence escaped artifact directory: %v", statErr)
	}
	if st.created.ID != "" || len(artifacts.registered) != 0 {
		t.Fatalf("failed evidence write persisted report=%q or registered=%q", st.created.ID, artifacts.registered)
	}
}

func TestCreateDoneSkipsEmptyVerifyConfig(t *testing.T) {
	verifier := &fakeVerifier{}
	st := &fakeStore{
		ok: true, projectOK: true,
		session: domain.SessionRecord{ID: "ao-7", ProjectID: "ao", Kind: domain.KindWorker},
		project: domain.ProjectRecord{ID: "ao"},
	}
	report, err := New(Deps{Store: st, Verifier: verifier, NewID: func() string { return "rpt_1" }}).Create(context.Background(), CreateInput{SessionID: "ao-7", State: domain.ReportDone, Note: "done"})
	if err != nil || report.Verification != nil || len(verifier.requests) != 0 {
		t.Fatalf("report=%+v runs=%d err=%v", report, len(verifier.requests), err)
	}
}

func TestCreateDoneCancellationDoesNotPersistReport(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	verifier := &fakeVerifier{
		results: []verification.Result{{Passed: false}},
		errs:    []error{context.Canceled},
	}
	st := &fakeStore{
		ok: true, projectOK: true,
		session: domain.SessionRecord{ID: "ao-7", ProjectID: "ao", Kind: domain.KindWorker, Metadata: domain.SessionMetadata{WorkspacePath: "/work/ao"}},
		project: domain.ProjectRecord{ID: "ao", Config: domain.ProjectConfig{Verify: []string{"go test ./..."}}},
	}
	_, err := New(Deps{Store: st, Verifier: verifier, EvidenceArtifacts: &fakeEvidenceArtifacts{}, DataDir: t.TempDir(), NewID: func() string { return "rpt_1" }}).Create(ctx, CreateInput{SessionID: "ao-7", State: domain.ReportDone, Note: "done"})
	if !errors.Is(err, context.Canceled) || st.created.ID != "" {
		t.Fatalf("error=%v persisted=%+v", err, st.created)
	}
}

func (f *fakeStore) GetReport(_ context.Context, id string) (domain.ReportRecord, bool, error) {
	return f.created, f.created.ID == id, nil
}
func (f *fakeStore) ListReportsByProject(context.Context, domain.ProjectID) ([]domain.ReportRecord, error) {
	return append([]domain.ReportRecord(nil), f.reports...), nil
}

func (f *fakeStore) ListReportsBySession(_ context.Context, id domain.SessionID) ([]domain.ReportRecord, error) {
	return slices.DeleteFunc(slices.Clone(f.reports), func(r domain.ReportRecord) bool { return r.SessionID != id }), nil
}

func TestListProjectOfNamedSessions(t *testing.T) {
	at := time.Date(2026, 9, 15, 1, 2, 3, 0, time.UTC)
	st := &fakeStore{reports: []domain.ReportRecord{
		{ID: "late", SessionID: "w1", ProjectID: "ao", CreatedAt: at.Add(time.Second)},
		{ID: "early", SessionID: "w2", ProjectID: "ao", CreatedAt: at},
		{ID: "other-worker", SessionID: "w3", ProjectID: "ao", CreatedAt: at},
		{ID: "other-project", SessionID: "w4", ProjectID: "else", CreatedAt: at},
	}}
	got, err := New(Deps{Store: st}).ListProject(context.Background(), "ao", "w1", "w4", "w2", "w1")
	if err != nil || len(got) != 2 || got[0].ID != "early" || got[1].ID != "late" {
		t.Fatalf("reports = %+v, err = %v", got, err)
	}
}

func TestListProjectIsReadOnlyAndOrdered(t *testing.T) {
	at := time.Date(2026, 9, 15, 1, 2, 3, 0, time.UTC)
	outputs := []domain.ReportOutput{
		{Kind: domain.ReportOutputArtifact, Reference: "first"},
		{Kind: domain.ReportOutputArtifact, Reference: "second"},
	}
	st := &fakeStore{reports: []domain.ReportRecord{
		{ID: "c", CreatedAt: at.Add(time.Second)},
		{ID: "b", CreatedAt: at, Outputs: outputs},
		{ID: "a", CreatedAt: at},
	}}
	got, err := New(Deps{Store: st}).ListProject(context.Background(), "ao")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[0].ID != "a" || got[1].ID != "b" || got[2].ID != "c" {
		t.Fatalf("report order = %+v", got)
	}
	if len(got[1].Outputs) != 2 || got[1].Outputs[0].Reference != "first" || got[1].Outputs[1].Reference != "second" {
		t.Fatalf("output position order = %+v", got[1].Outputs)
	}
}

func TestCreateDerivesOwnershipAndFixedDeliveryDeadlines(t *testing.T) {
	now := time.Date(2026, 9, 7, 1, 2, 3, 0, time.UTC)
	tests := []struct {
		name      string
		input     CreateInput
		available time.Time
		settles   time.Time
	}{
		{name: "free form batches for one hour", input: CreateInput{Message: "status"}, available: now.Add(time.Hour)},
		{name: "output only batches for one hour", input: CreateInput{Outputs: []domain.ReportOutput{{Kind: domain.ReportOutputArtifact, Reference: "result"}}}, available: now.Add(time.Hour)},
		{name: "checkpoint batches for one hour", input: CreateInput{State: domain.ReportCheckpoint, Note: "checkpoint"}, available: now.Add(time.Hour)},
		{name: "needs input is immediate", input: CreateInput{State: domain.ReportNeedsInput, Note: "decision"}, available: now},
		{name: "stuck is immediate", input: CreateInput{State: domain.ReportStuck, Note: "blocked"}, available: now},
		{name: "done settles for five minutes", input: CreateInput{State: domain.ReportDone, Note: "finished"}, available: now.Add(5 * time.Minute), settles: now.Add(5 * time.Minute)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st := &fakeStore{ok: true, session: domain.SessionRecord{ID: "ao-7", ProjectID: "ao", Kind: domain.KindWorker}}
			s := New(Deps{Store: st, Now: func() time.Time { return now }, NewID: func() string { return "rpt_1" }})
			tc.input.SessionID = "ao-7"
			r, err := s.Create(context.Background(), tc.input)
			if err != nil {
				t.Fatal(err)
			}
			if r.ID != "rpt_1" || r.ProjectID != "ao" || r.DeliveryState != domain.ReportPending || r.RepeatCount != 1 || !r.AvailableAt.Equal(tc.available) || !r.SettlementDeadline.Equal(tc.settles) {
				t.Fatalf("report=%+v", r)
			}
		})
	}
}

func TestCreateImmediateOnceIsReplaySafe(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	st := &fakeStore{ok: true, session: domain.SessionRecord{ID: "ao-7", ProjectID: "ao", Kind: domain.KindWorker}}
	created := 0
	svc := New(Deps{Store: st, Now: func() time.Time { return now }, OnCreated: func(context.Context, domain.ReportRecord) { created++ }})
	input := CreateInput{SessionID: "ao-7", Message: "worker stopped without reporting"}
	first, err := svc.CreateImmediateOnce(context.Background(), input, "session-contract-stall:ao-7:1")
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.CreateImmediateOnce(context.Background(), input, "session-contract-stall:ao-7:1")
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == "" || first.ID != second.ID || !first.AvailableAt.Equal(now) || first.DeliveryState != domain.ReportPending {
		t.Fatalf("first=%+v second=%+v", first, second)
	}
	if st.insertions != 1 || created != 1 {
		t.Fatalf("insertions=%d onCreated=%d, want one", st.insertions, created)
	}
}

func TestCreateMapsTerminalContractReportsToOutcome(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	deadline := now.Add(time.Hour)
	for _, tc := range []struct {
		name    string
		state   domain.ReportState
		note    string
		message string
		goal    string
		want    domain.SessionContractOutcome
	}{
		{name: "done meets contract", state: domain.ReportDone, note: "finished", goal: "ship it", want: domain.SessionContractOutcomeMet},
		{name: "needs input blocks contract", state: domain.ReportNeedsInput, note: "decision", goal: "ship it", want: domain.SessionContractOutcomeBlocked},
		{name: "stuck blocks contract", state: domain.ReportStuck, note: "blocked", goal: "ship it", want: domain.SessionContractOutcomeBlocked},
		{name: "checkpoint leaves contract open", state: domain.ReportCheckpoint, note: "working", goal: "ship it"},
		{name: "message leaves contract open", message: "progress", goal: "ship it"},
		{name: "ordinary worker has no contract outcome", state: domain.ReportDone, note: "finished"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := &fakeStore{ok: true, session: domain.SessionRecord{
				ID: "ao-7", ProjectID: "ao", Kind: domain.KindWorker,
				Goal: tc.goal, TimeboxDeadlineAt: func() *time.Time {
					if tc.goal == "" {
						return nil
					}
					return &deadline
				}(),
			}}
			_, err := New(Deps{Store: st, Now: func() time.Time { return now }}).Create(context.Background(), CreateInput{
				SessionID: "ao-7", State: tc.state, Note: tc.note, Message: tc.message,
			})
			if err != nil {
				t.Fatal(err)
			}
			if st.contractOutcome != tc.want {
				t.Fatalf("contract outcome = %q, want %q", st.contractOutcome, tc.want)
			}
		})
	}
}

func TestCreateDefendsValidationAndOwnership(t *testing.T) {
	worker := &fakeStore{ok: true, session: domain.SessionRecord{ID: "ao-2", ProjectID: "ao", Kind: domain.KindWorker}}
	routineWorker := &fakeStore{ok: true, session: domain.SessionRecord{ID: "ao-3", ProjectID: "ao", Kind: domain.KindWorker, RequestedOutput: domain.RequestedOutputRoutine}}
	for _, tc := range []struct {
		name  string
		store *fakeStore
		input CreateInput
	}{
		{"missing session", worker, CreateInput{Message: "message"}},
		{"unknown session", &fakeStore{}, CreateInput{SessionID: "ao-2", State: domain.ReportDone, Note: "done"}},
		{"orchestrator", &fakeStore{ok: true, session: domain.SessionRecord{ID: "ao-1", ProjectID: "ao", Kind: domain.KindOrchestrator}}, CreateInput{SessionID: "ao-1", State: domain.ReportDone, Note: "done"}},
		{"bad state", worker, CreateInput{SessionID: "ao-2", State: "bad", Note: "note"}},
		{"bad PR", worker, CreateInput{SessionID: "ao-2", Outputs: []domain.ReportOutput{{Kind: domain.ReportOutputPRCreated, Reference: "https://example.com/x"}}}},
		{"long note", worker, CreateInput{SessionID: "ao-2", State: domain.ReportDone, Note: strings.Repeat("x", domain.MaxReportTextCharacters+1)}},
		{"routine note over its limit", routineWorker, CreateInput{SessionID: "ao-3", State: domain.ReportDone, Note: strings.Repeat("x", domain.MaxReportNoteCharacters+1)}},
		{"routine checkpoint over the usual limit", routineWorker, CreateInput{SessionID: "ao-3", State: domain.ReportCheckpoint, Note: strings.Repeat("x", domain.MaxReportTextCharacters+1)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(Deps{Store: tc.store}).Create(context.Background(), tc.input)
			if err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

type artifactCalls []string

func (a *artifactCalls) RecordReportedArtifact(_ context.Context, id domain.SessionID, reference string) {
	*a = append(*a, string(id)+" "+reference)
}

func TestCreateShowsEachReportedArtifactAfterTheReportIsStored(t *testing.T) {
	st := &fakeStore{ok: true, session: domain.SessionRecord{ID: "ao-7", ProjectID: "ao", Kind: domain.KindWorker}}
	var calls artifactCalls
	r, err := New(Deps{Store: st, Artifacts: &calls}).Create(context.Background(), CreateInput{
		SessionID: "ao-7", State: domain.ReportDone, Note: "done",
		Outputs: []domain.ReportOutput{
			{Kind: domain.ReportOutputArtifact, Reference: "report.html"},
			{Kind: domain.ReportOutputPRCreated, Reference: "https://github.com/o/r/pull/1"},
			{Kind: domain.ReportOutputArtifact, Reference: "/abs/notes.md"},
		},
	})
	if err != nil || r.ID == "" || st.created.ID != r.ID {
		t.Fatalf("report = %+v, %v", r, err)
	}
	if len(calls) != 2 || calls[0] != "ao-7 report.html" || calls[1] != "ao-7 /abs/notes.md" {
		t.Fatalf("recorded = %q, want the two artifacts in order", calls)
	}

	// A refused report shows nothing.
	calls = nil
	if _, err := New(Deps{Store: &fakeStore{}, Artifacts: &calls}).Create(context.Background(), CreateInput{
		SessionID: "ao-7", Outputs: []domain.ReportOutput{{Kind: domain.ReportOutputArtifact, Reference: "report.html"}},
	}); err == nil || len(calls) != 0 {
		t.Fatalf("unknown session: err = %v, recorded %q", err, calls)
	}
}

type reportAgents map[domain.AgentHarness]ports.Agent

func (a reportAgents) Agent(h domain.AgentHarness) (ports.Agent, bool) {
	agent, ok := a[h]
	return agent, ok
}

func TestStandaloneWorkerReportsNeedALocalTarget(t *testing.T) {
	store := &fakeStore{
		ok:      true,
		session: domain.SessionRecord{ID: "kid", Kind: domain.KindWorker, ParentSessionID: "lead", ParentHostID: "other"},
		others:  map[domain.SessionID]domain.SessionRecord{"lead": {ID: "lead", Kind: domain.KindWorker, Mode: domain.SessionModeChat}},
	}
	agents := reportAgents{domain.HarnessClaudeCode: claudecode.New(), domain.HarnessOpenCodeV2: opencodev2.New()}
	svc := New(Deps{Store: store, Agents: agents, Verifier: &fakeVerifier{}})
	wantRefusal := func(state domain.ReportState) {
		t.Helper()
		_, err := svc.Create(t.Context(), CreateInput{SessionID: "kid", State: state, Note: "update"})
		var refused *apierr.Error
		if !errors.As(err, &refused) || refused.Kind != apierr.KindInvalid || refused.Code != "REPORT_PROJECT_REQUIRED" {
			t.Fatalf("%s without a local target: %v", state, err)
		}
		if store.created.ID != "" || store.contractOutcome != domain.SessionContractOutcomeNone {
			t.Fatal("saved a report without a recipient")
		}
	}
	wantRefusal(domain.ReportDone)
	wantRefusal(domain.ReportCheckpoint)

	store.session.ParentHostID = ""
	lead := store.others["lead"]
	lead.Activity.State = domain.ActivityExited
	store.others["lead"] = lead
	wantRefusal(domain.ReportDone)

	lead.Activity.State = domain.ActivityActive
	lead.Mode, lead.Harness, lead.Metadata.RuntimeLaunchID = domain.SessionModeTUI, domain.HarnessOpenCodeV2, "launch"
	store.others["lead"] = lead
	wantRefusal(domain.ReportDone)

	wantQueued := func() {
		t.Helper()
		store.others["lead"] = lead
		got, err := svc.Create(t.Context(), CreateInput{SessionID: "kid", State: domain.ReportDone, Note: "finished"})
		if err != nil || got.TargetSessionID != "lead" || got.Verification != nil {
			t.Fatalf("local report: target=%q verification=%v err=%v", got.TargetSessionID, got.Verification, err)
		}
	}
	lead.Mode = domain.SessionModeChat
	wantQueued()
	lead.Mode, lead.Harness, lead.Metadata.RuntimeLaunchID = domain.SessionModeTUI, domain.HarnessClaudeCode, ""
	wantQueued()
}

func TestCreateTargetsTheSessionThatStartedTheWorkerUnlessItIsAnOrchestrator(t *testing.T) {
	tests := []struct {
		name   string
		parent domain.SessionID
		others map[domain.SessionID]domain.SessionRecord
		want   domain.SessionID
	}{
		{name: "worker parent", parent: "lead", others: map[domain.SessionID]domain.SessionRecord{"lead": {ID: "lead", ProjectID: "p", Kind: domain.KindWorker}}, want: "lead"},
		{name: "orchestrator parent", parent: "orch", others: map[domain.SessionID]domain.SessionRecord{"orch": {ID: "orch", ProjectID: "p", Kind: domain.KindOrchestrator}}},
		{name: "parent on another machine", parent: "remote-7", others: map[domain.SessionID]domain.SessionRecord{}},
		{name: "no parent"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			st := &fakeStore{session: domain.SessionRecord{ID: "kid", ProjectID: "p", Kind: domain.KindWorker, ParentSessionID: tt.parent}, ok: true, others: tt.others}
			if _, err := New(Deps{Store: st}).Create(context.Background(), CreateInput{SessionID: "kid", State: domain.ReportDone, Note: "done"}); err != nil {
				t.Fatal(err)
			}
			if st.created.TargetSessionID != tt.want {
				t.Fatalf("target = %q, want %q", st.created.TargetSessionID, tt.want)
			}
		})
	}
}

type insideStore struct {
	fakeStore
	inside   *bool
	outsides int
}

func (s *insideStore) CreateReport(ctx context.Context, r domain.ReportRecord) (domain.ReportRecord, error) {
	if !*s.inside {
		s.outsides++
	}
	return s.fakeStore.CreateReport(ctx, r)
}

func TestCreateInsertsAndClassifiesInsideOneSerializedStep(t *testing.T) {
	inside := false
	st := &insideStore{fakeStore: fakeStore{session: domain.SessionRecord{ID: "w", ProjectID: "p", Kind: domain.KindWorker}, ok: true}, inside: &inside}
	classified, classifiedOutside, serialized := 0, 0, 0
	svc := New(Deps{
		Store: st,
		OnCreated: func(context.Context, domain.ReportRecord) {
			classified++
			if !inside {
				classifiedOutside++
			}
		},
		Serialize: func(_ context.Context, fn func()) error {
			serialized++
			inside = true
			fn()
			inside = false
			return nil
		},
	})
	if _, err := svc.Create(context.Background(), CreateInput{SessionID: "w", State: domain.ReportStuck, Note: "blocked"}); err != nil {
		t.Fatal(err)
	}
	if err := svc.FileForSubagent(context.Background(), domain.SessionRecord{ID: "w", ProjectID: "p", Kind: domain.KindSubagent}, SubagentReport{ID: "rpt_sub", State: domain.ReportDone, Note: "done"}); err != nil {
		t.Fatal(err)
	}
	if serialized != 2 || classified != 2 || st.outsides != 0 || classifiedOutside != 0 {
		t.Fatalf("serialized %d, classified %d; outside: inserts %d, classifications %d", serialized, classified, st.outsides, classifiedOutside)
	}
}

type watchStore struct {
	insideStore
	reads, outsideReads int
}

func (s *watchStore) GetOrchestratorFollowUp(_ context.Context, id string) (domain.OrchestratorFollowUp, bool, error) {
	s.reads++
	if !*s.inside {
		s.outsideReads++
	}
	return domain.OrchestratorFollowUp{ID: id, ProjectID: "p", TargetSessionID: "w", Kind: domain.FollowUpEventWatch,
		MatchState: "checkpoint", Instruction: "it runs", Status: domain.FollowUpOpen}, true, nil
}

func TestWatchConfirmationIsCheckedInsideTheSerializedStep(t *testing.T) {
	inside := false
	st := &watchStore{insideStore: insideStore{fakeStore: fakeStore{session: domain.SessionRecord{ID: "w", ProjectID: "p", Kind: domain.KindWorker}, ok: true}, inside: &inside}}
	svc := New(Deps{Store: st, Serialize: func(_ context.Context, fn func()) error { inside = true; fn(); inside = false; return nil }})
	if _, err := svc.Create(context.Background(), CreateInput{SessionID: "w", State: domain.ReportCheckpoint, Note: "it runs", FollowUpID: "fu_1"}); err != nil {
		t.Fatal(err)
	}
	if st.reads == 0 || st.outsideReads != 0 {
		t.Fatalf("watch read %d times, %d outside the serialized step", st.reads, st.outsideReads)
	}
}

func TestCreateStoresNothingWhenTheSerializedStepCannotStart(t *testing.T) {
	st := &fakeStore{session: domain.SessionRecord{ID: "w", ProjectID: "p", Kind: domain.KindWorker}, ok: true}
	svc := New(Deps{Store: st, Serialize: func(context.Context, func()) error { return context.Canceled }})
	if _, err := svc.Create(context.Background(), CreateInput{SessionID: "w", State: domain.ReportStuck, Note: "blocked"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Create = %v, want context.Canceled", err)
	}
	if st.created.ID != "" {
		t.Fatalf("stored %+v", st.created)
	}
}

func TestCreateTakesARoutinesWholeResultInItsDoneNote(t *testing.T) {
	store := &fakeStore{ok: true, session: domain.SessionRecord{ID: "ao-3", ProjectID: "ao", Kind: domain.KindWorker, RequestedOutput: domain.RequestedOutputRoutine}}
	note := strings.Repeat("x", domain.MaxReportNoteCharacters)
	rec, err := New(Deps{Store: store}).Create(context.Background(), CreateInput{SessionID: "ao-3", State: domain.ReportDone, Note: note})
	if err != nil || rec.Note != note {
		t.Fatalf("routine done note of %d characters: %v", len(note), err)
	}
}

func TestCreateNamesTheNoteLimitForALongNoteFromAnOrdinaryWorker(t *testing.T) {
	store := &fakeStore{ok: true, session: domain.SessionRecord{ID: "ao-2", ProjectID: "ao", Kind: domain.KindWorker}}
	_, err := New(Deps{Store: store}).Create(context.Background(), CreateInput{SessionID: "ao-2", State: domain.ReportDone, Note: strings.Repeat("x", domain.MaxReportTextCharacters+1)})
	if err == nil || !strings.Contains(err.Error(), "at most 1000 characters") {
		t.Fatalf("long note from an ordinary worker = %v, want the limit named", err)
	}
}
