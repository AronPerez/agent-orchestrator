package decision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
	"github.com/aoagents/agent-orchestrator/backend/internal/workspacesnapshot"
)

type decisionServiceFixture struct {
	service  *Service
	store    *sqlite.Store
	appended *[]domain.DecisionEntry
	now      *time.Time
	orch     domain.SessionID
	epic     domain.SessionID
	w1       domain.SessionID
	w2       domain.SessionID
	loose    domain.SessionID
}

func newDecisionService(t *testing.T) decisionServiceFixture {
	t.Helper()
	ctx := context.Background()
	store := sqlitetest.MustOpen(t)
	base := time.UnixMilli(1_000_000).UTC()
	if err := store.UpsertProject(ctx, domain.ProjectRecord{
		ID: "shop", Path: t.TempDir(), DisplayName: "Shop", RegisteredAt: base,
	}); err != nil {
		t.Fatal(err)
	}
	create := func(project domain.ProjectID, kind domain.SessionKind, name string, parent domain.SessionID) domain.SessionID {
		t.Helper()
		record, err := store.CreateSession(ctx, domain.SessionRecord{
			ProjectID: project, ParentSessionID: parent, Kind: kind, Harness: domain.HarnessFake,
			DisplayName: name, Mode: domain.SessionModeTUI,
			Activity:  domain.Activity{State: domain.ActivityActive, LastActivityAt: base},
			Metadata:  domain.SessionMetadata{Branch: "ao/test/" + name, WorkspacePath: "/tmp/" + name},
			CreatedAt: base, UpdatedAt: base, AutoInjectReview: true, AutoInjectCI: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return record.ID
	}
	orch := create("shop", domain.KindOrchestrator, "Orchestrator", "")
	epic := create("shop", domain.KindWorker, "Checkout epic", orch)
	w1 := create("shop", domain.KindWorker, "w-1", epic)
	w2 := create("shop", domain.KindWorker, "w-2", epic)
	loose := create("", domain.KindWorker, "loose", "")

	now := base
	clock := func() time.Time {
		at := now
		now = now.Add(time.Second)
		return at
	}
	nextID := 0
	newID := func(prefix string) string {
		nextID++
		return fmt.Sprintf("%s%d", prefix, nextID)
	}
	var appended []domain.DecisionEntry
	service := New(Deps{
		Store: store, HostID: "h_a", MachineLabel: func() string { return "mac-mini" },
		Now: clock, NewID: newID, OnAppended: func(entry domain.DecisionEntry) { appended = append(appended, entry) },
	})
	return decisionServiceFixture{
		service: service, store: store, appended: &appended, now: &now,
		orch: orch, epic: epic, w1: w1, w2: w2, loose: loose,
	}
}

func validRaiseInput() RaiseInput {
	return RaiseInput{
		Title:   "Which auth scheme should the proxy use?",
		Context: "The connector calls the proxy for each tenant.",
		Options: []domain.DecisionOption{
			{Label: "OAuth client credentials", Consequence: "One app registration per tenant.", Recommended: true},
			{Label: "Per-tenant API keys", Consequence: "Customers rotate keys by hand."},
		},
	}
}

func TestRaiseRecordsWhoWhereAndWhichStream(t *testing.T) {
	fixture := newDecisionService(t)
	call, err := fixture.service.Raise(context.Background(), Actor{Session: fixture.w1}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	if call.ID != "dec_1" || call.Origin != "h_a" || call.State != domain.DecisionStateNeedsYou {
		t.Fatalf("call = %+v", call)
	}
	if call.Raised.ProjectID != "shop" || call.Raised.ProjectName != "Shop" || call.Raised.MachineLabel != "mac-mini" ||
		call.Raised.OwnerSessionID != fixture.w1 || call.Raised.OwnerSessionName != "w-1" ||
		call.Raised.StreamSessionID != fixture.epic || call.Raised.StreamName != "Checkout epic" {
		t.Fatalf("raised payload = %+v", call.Raised)
	}
	entries := *fixture.appended
	if len(entries) != 1 || entries[0].ID != "dent_2" || entries[0].Kind != domain.DecisionKindRaised ||
		entries[0].AuthorKind != domain.DecisionAuthorSession || entries[0].AuthorSession != fixture.w1 {
		t.Fatalf("appended = %+v", entries)
	}
}

func TestRaiseFromASessionWithNoProject(t *testing.T) {
	fixture := newDecisionService(t)
	call, err := fixture.service.Raise(context.Background(), Actor{Session: fixture.loose}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	if call.Raised.ProjectID != "" || call.Raised.StreamSessionID != "" || call.Raised.OwnerSessionID != fixture.loose {
		t.Fatalf("raised payload = %+v", call.Raised)
	}
}

func TestRaiseNormalizesStoredText(t *testing.T) {
	fixture := newDecisionService(t)
	input := validRaiseInput()
	input.Title = "  Which auth scheme?  "
	input.Context = "\n Context for the choice. \t"
	input.Options[0].Label = "  OAuth  "
	input.Options[0].Consequence = "  Use one registration.  "
	input.Links = []domain.DecisionLink{{Label: "  Design  ", URL: "  https://example.com/design  "}}
	input.Reference = "  SKY-12  "
	input.RecommendWhy = "  One registration is less to rotate.  "
	call, err := fixture.service.Raise(context.Background(), Actor{Session: fixture.w1}, input)
	if err != nil {
		t.Fatal(err)
	}
	if call.Raised.Title != "Which auth scheme?" || call.Raised.Context != "Context for the choice." ||
		call.Raised.Options[0].Label != "OAuth" || call.Raised.Options[0].Consequence != "Use one registration." ||
		call.Raised.Links[0] != (domain.DecisionLink{Label: "Design", URL: "https://example.com/design"}) ||
		call.Raised.Reference != "SKY-12" || call.Raised.RecommendWhy != "One registration is less to rotate." {
		t.Fatalf("raised payload = %+v", call.Raised)
	}
}

func TestRaiseRefusals(t *testing.T) {
	fixture := newDecisionService(t)
	if _, err := fixture.service.Raise(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, validRaiseInput()); apiCode(err) != "DECISION_SESSION_REQUIRED" {
		t.Fatalf("no session error = %v", err)
	}
	if _, err := fixture.service.Raise(context.Background(), Actor{Session: "ghost"}, validRaiseInput()); apiCode(err) != "SESSION_NOT_FOUND" {
		t.Fatalf("unknown session error = %v", err)
	}
	invalid := validRaiseInput()
	invalid.Options[0].Recommended = false
	if _, err := fixture.service.Raise(context.Background(), Actor{Session: fixture.w1}, invalid); apiCode(err) != "DECISION_INVALID" {
		t.Fatalf("invalid call error = %v", err)
	} else {
		var apiError *apierr.Error
		if !errors.As(err, &apiError) || apiError.Details["rule"] != "recommended_count" || apiError.Message != "Mark exactly one option as recommended; this call marks 0." {
			t.Fatalf("invalid call details = %+v", apiError)
		}
	}
	withoutHost := New(Deps{Store: fixture.store, MachineLabel: func() string { return "mac-mini" }})
	if _, err := withoutHost.Raise(context.Background(), Actor{Session: fixture.w1}, validRaiseInput()); apiCode(err) != "DECISION_HOST_UNKNOWN" {
		t.Fatalf("host error = %v", err)
	}
}

func TestListAndGet(t *testing.T) {
	fixture := newDecisionService(t)
	ctx := context.Background()
	mine, err := fixture.service.Raise(ctx, Actor{Session: fixture.w1}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := fixture.service.Raise(ctx, Actor{Session: fixture.w2}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	early, err := fixture.service.Raise(ctx, Actor{Session: fixture.epic}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	calls, err := fixture.service.List(ctx, Actor{Session: fixture.w1}, ScopeMine)
	if err != nil || callIDs(calls) != mine.ID {
		t.Fatalf("mine = %q, err=%v", callIDs(calls), err)
	}
	calls, err = fixture.service.List(ctx, Actor{Surface: domain.RequestSurfaceCLI}, ScopeNeedsYou)
	if err != nil || callIDs(calls) != mine.ID+","+theirs.ID+","+early.ID {
		t.Fatalf("needs you = %q, err=%v", callIDs(calls), err)
	}
	if _, err := fixture.service.List(ctx, Actor{Surface: domain.RequestSurfaceCLI}, ScopeMine); apiCode(err) != "DECISION_SESSION_REQUIRED" {
		t.Fatalf("mine without session error = %v", err)
	}
	if _, err := fixture.service.List(ctx, Actor{Session: fixture.w1}, Scope("everything")); apiCode(err) != "DECISION_SCOPE_INVALID" {
		t.Fatalf("invalid scope error = %v", err)
	}
	detail, err := fixture.service.Get(ctx, early.ID)
	if err != nil || len(detail.Entries) != 1 || detail.Call.Raised.StreamSessionID != fixture.epic || detail.Call.Raised.StreamName != "Checkout epic" {
		t.Fatalf("detail = %+v, err=%v", detail, err)
	}
	if _, err := fixture.service.Get(ctx, "dec_missing"); apiCode(err) != "DECISION_NOT_FOUND" {
		t.Fatalf("missing detail error = %v", err)
	}
}

func TestMineIncludesCallsDeliveredToAFallbackSession(t *testing.T) {
	fixture := newDecisionService(t)
	ctx := context.Background()
	call, err := fixture.service.Raise(ctx, Actor{Session: fixture.w1}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	call, err = fixture.service.Answer(ctx, Actor{Surface: domain.RequestSurfaceCLI}, call.ID, AnswerInput{Choice: string(domain.DecisionChoiceOption), Option: 1})
	if err != nil {
		t.Fatal(err)
	}
	appendDeliveredEntry(t, fixture, call, fixture.orch)

	calls, err := fixture.service.List(ctx, Actor{Session: fixture.orch}, ScopeMine)
	if err != nil || callIDs(calls) != call.ID {
		t.Fatalf("fallback mine = %q, err=%v; want %q", callIDs(calls), err, call.ID)
	}
}

func TestSearchPutsTheSameProjectFirst(t *testing.T) {
	fixture := newDecisionService(t)
	ctx := context.Background()
	elsewhere, err := fixture.service.Raise(ctx, Actor{Session: fixture.loose}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	here, err := fixture.service.Raise(ctx, Actor{Session: fixture.w2}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	calls, err := fixture.service.Search(ctx, Actor{Session: fixture.w1}, "auth scheme", 0)
	if err != nil || callIDs(calls) != here.ID+","+elsewhere.ID {
		t.Fatalf("search = %q, err=%v", callIDs(calls), err)
	}
	if _, err := fixture.service.Search(ctx, Actor{Session: fixture.w1}, "  ", 0); apiCode(err) != "DECISION_QUERY_REQUIRED" {
		t.Fatalf("blank search error = %v", err)
	}
}

func TestSearchAppliesProjectAndRetirementPriorityBeforeLimit(t *testing.T) {
	fixture := newDecisionService(t)
	ctx := context.Background()
	for range 20 {
		if _, err := fixture.service.Raise(ctx, Actor{Session: fixture.loose}, validRaiseInput()); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 20 {
		call, err := fixture.service.Raise(ctx, Actor{Session: fixture.w1}, validRaiseInput())
		if err != nil {
			t.Fatal(err)
		}
		retireDecisionForTest(t, fixture, call, i)
	}
	current, err := fixture.service.Raise(ctx, Actor{Session: fixture.w2}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}

	calls, err := fixture.service.Search(ctx, Actor{Session: fixture.w1}, "auth scheme", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 20 || calls[0].ID != current.ID || calls[0].Retired {
		t.Fatalf("search first = %+v, len=%d, want current %s", calls[0], len(calls), current.ID)
	}
	for i, call := range calls[1:] {
		if call.Raised.ProjectID != "shop" || !call.Retired {
			t.Fatalf("search[%d] = %+v, want retired shop call", i+1, call)
		}
	}
}

func TestSearchAppliesProjectlessSessionPriorityBeforeLimit(t *testing.T) {
	t.Run("at the limit", func(t *testing.T) {
		fixture := newDecisionService(t)
		ctx := context.Background()
		for range 20 {
			if _, err := fixture.service.Raise(ctx, Actor{Session: fixture.w1}, validRaiseInput()); err != nil {
				t.Fatal(err)
			}
		}
		projectless, err := fixture.service.Raise(ctx, Actor{Session: fixture.loose}, validRaiseInput())
		if err != nil {
			t.Fatal(err)
		}

		calls, err := fixture.service.Search(ctx, Actor{Session: fixture.loose}, "auth scheme", 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(calls) != 20 || calls[0].ID != projectless.ID {
			t.Fatalf("search first=%q len=%d, want projectless %s first", callIDs(calls[:min(len(calls), 1)]), len(calls), projectless.ID)
		}
	})

	t.Run("under the limit", func(t *testing.T) {
		fixture := newDecisionService(t)
		ctx := context.Background()
		project, err := fixture.service.Raise(ctx, Actor{Session: fixture.w1}, validRaiseInput())
		if err != nil {
			t.Fatal(err)
		}
		projectless, err := fixture.service.Raise(ctx, Actor{Session: fixture.loose}, validRaiseInput())
		if err != nil {
			t.Fatal(err)
		}
		retireDecisionForTest(t, fixture, projectless, 0)

		calls, err := fixture.service.Search(ctx, Actor{Session: fixture.loose}, "auth scheme", 0)
		if err != nil || callIDs(calls) != projectless.ID+","+project.ID {
			t.Fatalf("search=%q err=%v, want projectless call first", callIDs(calls), err)
		}
	})
}

func TestListDoesNotHideOutstandingCallsPastOldCaps(t *testing.T) {
	fixture := newDecisionService(t)
	ctx := context.Background()
	var latest domain.DecisionCall
	for range 201 {
		var err error
		latest, err = fixture.service.Raise(ctx, Actor{Session: fixture.w1}, validRaiseInput())
		if err != nil {
			t.Fatal(err)
		}
	}
	mine, err := fixture.service.List(ctx, Actor{Session: fixture.w1}, ScopeMine)
	if err != nil || len(mine) != 201 || mine[0].ID != latest.ID {
		t.Fatalf("mine len=%d first=%q err=%v", len(mine), callIDs(mine[:min(len(mine), 1)]), err)
	}
	needsYou, err := fixture.service.List(ctx, Actor{Surface: domain.RequestSurfaceCLI}, ScopeNeedsYou)
	if err != nil || len(needsYou) != 201 || needsYou[len(needsYou)-1].ID != latest.ID {
		t.Fatalf("needs you len=%d err=%v", len(needsYou), err)
	}
}

func retireDecisionForTest(t *testing.T, fixture decisionServiceFixture, call domain.DecisionCall, index int) {
	t.Helper()
	raw, err := json.Marshal(domain.DecisionRetiredPayload{Retired: true})
	if err != nil {
		t.Fatal(err)
	}
	at := time.UnixMilli(3_000_000 + int64(index)).UTC()
	_, _, err = fixture.store.AppendDecisionEntry(context.Background(), domain.DecisionEntry{
		ID: fmt.Sprintf("dent_retire_%d", index), Origin: "h_a", CallID: call.ID,
		Kind: domain.DecisionKindRetired, Payload: raw, WrittenAt: at,
		AuthorKind: domain.DecisionAuthorPerson, AuthorSurface: domain.RequestSurfaceCLI,
	}, at)
	if err != nil {
		t.Fatal(err)
	}
}

func apiCode(err error) string {
	var apiError *apierr.Error
	if errors.As(err, &apiError) {
		return apiError.Code
	}
	return ""
}

func callIDs(calls []domain.DecisionCall) string {
	result := ""
	for i, call := range calls {
		if i > 0 {
			result += ","
		}
		result += call.ID
	}
	return result
}

func TestResultRevisionComparison(t *testing.T) {
	for _, tc := range []struct {
		name, seen, stored, current string
		captureErr                  error
		outdated, failed            bool
	}{
		{"matching", "v1", "v1", "v1", nil, false, false},
		{"different seen", "v2", "v1", "v1", nil, true, false},
		{"changed workspace", "v1", "v1", "v2", nil, true, false},
		{"missing seen", "", "v1", "", errors.New("unreadable"), true, false},
		{"unreadable", "v1", "v1", "", errors.New("unreadable"), false, true},
		{"dirty", "v1", "v1", "", fmt.Errorf("wrapped: %w", workspacesnapshot.ErrDirty), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resultRevisionOutdated(tc.seen, tc.stored, tc.current, tc.captureErr)
			if got != tc.outdated || (err != nil) != tc.failed {
				t.Fatalf("outdated=%t err=%v", got, err)
			}
		})
	}
}

type resultTestStore struct {
	Store
	report domain.ReportRecord
	latest domain.SessionDoneReport
}

func (s *resultTestStore) GetReport(_ context.Context, id string) (domain.ReportRecord, bool, error) {
	return s.report, s.report.ID == id, nil
}

func (s *resultTestStore) ListLatestDoneReportsForSessions(_ context.Context, ids []domain.SessionID) (map[domain.SessionID]domain.SessionDoneReport, error) {
	return map[domain.SessionID]domain.SessionDoneReport{ids[0]: s.latest}, nil
}

func TestResultRaiseAndAnswer(t *testing.T) {
	ctx := context.Background()
	f := newDecisionService(t)
	f.service.store = &resultTestStore{Store: f.store, report: domain.ReportRecord{ID: "rpt_test", SessionID: f.w1, State: domain.ReportDone}, latest: domain.SessionDoneReport{ID: "rpt_test"}}
	current := "revision-one"
	f.service.workspaceSnapshot = func(context.Context, string, []domain.SessionWorktreeRecord) (string, error) { return current, nil }
	input := validRaiseInput()
	input.ResultReportID = "rpt_test"
	input.Options = nil
	call, err := f.service.Raise(ctx, Actor{Session: f.epic}, input)
	if err != nil || call.Raised.Result == nil || call.Raised.Result.WorkspaceRevision != current || call.Raised.Result.SessionID != f.w1 {
		t.Fatalf("raise: %+v err=%v", call.Raised.Result, err)
	}
	answer := AnswerInput{Choice: domain.DecisionChoiceOption, Option: 1, SeenResultRevision: current, IdempotencyKey: "same-request"}
	answered, err := f.service.Answer(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, answer)
	if err != nil {
		t.Fatal(err)
	}
	current = "revision-two"
	replayed, err := f.service.Answer(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, answer)
	if err != nil || replayed.StandingEntryID != answered.StandingEntryID {
		t.Fatalf("replay=%+v err=%v", replayed, err)
	}
	answer.IdempotencyKey = "different-request"
	if _, err = f.service.Answer(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, answer); apiCode(err) != "DECISION_RESULT_OUTDATED" {
		t.Fatalf("changed error=%v", err)
	}
	answer.SeenResultRevision = ""
	if _, err = f.service.Answer(ctx, Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, answer); err != nil {
		t.Fatalf("missing seen: %v", err)
	}
}

func TestResultFreshnessOnReadsAndWrites(t *testing.T) {
	ctx := context.Background()
	f := newDecisionService(t)
	f.service.store = &resultTestStore{Store: f.store, report: domain.ReportRecord{ID: "rpt_test", SessionID: f.w1, State: domain.ReportDone}, latest: domain.SessionDoneReport{ID: "rpt_test"}}
	current := "v1"
	f.service.workspaceSnapshot = func(context.Context, string, []domain.SessionWorktreeRecord) (string, error) { return current, nil }
	input := validRaiseInput()
	input.ResultReportID = "rpt_test"
	input.Options = nil
	call, err := f.service.Raise(ctx, Actor{Session: f.epic}, input)
	if err != nil || call.ResultFreshness != "current" {
		t.Fatalf("raise freshness=%q err=%v", call.ResultFreshness, err)
	}
	current = "v2"
	detail, err := f.service.Get(ctx, call.ID)
	if err != nil || detail.Call.ResultFreshness != "outdated" {
		t.Fatalf("read freshness=%q err=%v", detail.Call.ResultFreshness, err)
	}
	f.service.workspaceSnapshot = func(context.Context, string, []domain.SessionWorktreeRecord) (string, error) {
		return "", fmt.Errorf("session worktree: %w", workspacesnapshot.ErrDirty)
	}
	detail, err = f.service.Get(ctx, call.ID)
	if err != nil || detail.Call.ResultFreshness != "outdated" {
		t.Fatalf("dirty freshness=%q err=%v", detail.Call.ResultFreshness, err)
	}
	f.service.hostID = "remote"
	detail, err = f.service.Get(ctx, call.ID)
	if err != nil || detail.Call.ResultFreshness != "unknown" {
		t.Fatalf("remote freshness=%q err=%v", detail.Call.ResultFreshness, err)
	}
}

func TestResultRepositoryCommitsSurviveSyncAndRemainIndependent(t *testing.T) {
	ctx := context.Background()
	f := newDecisionService(t)
	f.service.store = &resultTestStore{Store: f.store, report: domain.ReportRecord{ID: "rpt_test", SessionID: f.w1, State: domain.ReportDone}, latest: domain.SessionDoneReport{ID: "rpt_test"}}
	reviewed := []domain.WorkspaceRepositoryCommit{{Name: "app", Commit: "abc123"}, {Name: "lib", Commit: "def456"}}
	current, fresh := "v1", reviewed
	f.service.workspaceSnapshotDetails = func(context.Context, string, []domain.SessionWorktreeRecord) (string, []domain.WorkspaceRepositoryCommit, error) {
		return current, fresh, nil
	}
	input := validRaiseInput()
	input.ResultReportID, input.Options = "rpt_test", nil
	call, err := f.service.Raise(ctx, Actor{Session: f.epic}, input)
	if err != nil || !reflect.DeepEqual(call.Raised.Result.Repositories, reviewed) || !reflect.DeepEqual(call.ResultCurrentRepositories, reviewed) {
		t.Fatalf("raise=%+v err=%v", call, err)
	}
	b := linkToFixture(t, f)
	b.sync(t)
	remote, err := b.service.Get(ctx, call.ID)
	if err != nil || !reflect.DeepEqual(remote.Call.Raised.Result.Repositories, reviewed) || len(remote.Call.ResultCurrentRepositories) != 0 {
		t.Fatalf("synced=%+v err=%v", remote.Call, err)
	}
	fresh = nil
	for _, tc := range []struct{ revision, freshness string }{{"v1", "current"}, {"v2", "outdated"}} {
		current = tc.revision
		detail, err := f.service.Get(ctx, call.ID)
		if err != nil || detail.Call.ResultFreshness != tc.freshness || !reflect.DeepEqual(detail.Call.Raised.Result.Repositories, reviewed) || len(detail.Call.ResultCurrentRepositories) != 0 {
			t.Fatalf("read=%+v err=%v", detail.Call, err)
		}
	}
}

func TestResultRepositoryListDoesNotMakeRaiseTooLarge(t *testing.T) {
	for _, tc := range []struct {
		name     string
		evidence string
		wantCode string
	}{
		{"list only", "", ""},
		{"result still too large", strings.Repeat("x", domain.MaxDecisionSyncPayloadBytes), "DECISION_INVALID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDecisionService(t)
			f.service.store = &resultTestStore{Store: f.store, report: domain.ReportRecord{ID: "rpt_test", SessionID: f.w1, State: domain.ReportDone, Verification: &domain.ReportVerification{WorkspaceRevision: "v1", Evidence: tc.evidence}}, latest: domain.SessionDoneReport{ID: "rpt_test"}}
			f.service.workspaceSnapshotDetails = func(context.Context, string, []domain.SessionWorktreeRecord) (string, []domain.WorkspaceRepositoryCommit, error) {
				return "v1", []domain.WorkspaceRepositoryCommit{{Name: strings.Repeat("r", domain.MaxDecisionSyncPayloadBytes), Commit: "abc"}}, nil
			}
			input := validRaiseInput()
			input.ResultReportID, input.Options = "rpt_test", nil
			call, err := f.service.Raise(context.Background(), Actor{Session: f.epic}, input)
			if apiCode(err) != tc.wantCode {
				t.Fatalf("error=%v want code=%q", err, tc.wantCode)
			}
			if err == nil && (call.Raised.Result.WorkspaceRevision != "v1" || len(call.Raised.Result.Repositories) != 0 || call.ResultFreshness != "current") {
				t.Fatalf("call=%+v", call)
			}
		})
	}
}

func TestResultRaiseRequiresVerifiedRevision(t *testing.T) {
	for _, tc := range []struct {
		name         string
		verification *domain.ReportVerification
		current      string
		captureErr   error
		wantCode     string
	}{
		{"matching", &domain.ReportVerification{State: domain.ReportVerificationPassed, WorkspaceRevision: "v1"}, "v1", nil, ""},
		{"different", &domain.ReportVerification{State: domain.ReportVerificationPassed, WorkspaceRevision: "v1"}, "v2", nil, "DECISION_RESULT_INVALID"},
		{"unknown verified revision", &domain.ReportVerification{State: domain.ReportVerificationPassed}, "v1", nil, "DECISION_RESULT_INVALID"},
		{"dirty", &domain.ReportVerification{State: domain.ReportVerificationPassed, WorkspaceRevision: "v1"}, "", workspacesnapshot.ErrDirty, "DECISION_RESULT_INVALID"},
		{"no verification", nil, "v1", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDecisionService(t)
			f.service.store = &resultTestStore{Store: f.store, report: domain.ReportRecord{ID: "rpt_test", SessionID: f.w1, State: domain.ReportDone, Verification: tc.verification}, latest: domain.SessionDoneReport{ID: "rpt_test"}}
			f.service.workspaceSnapshot = func(context.Context, string, []domain.SessionWorktreeRecord) (string, error) {
				return tc.current, tc.captureErr
			}
			input := validRaiseInput()
			input.ResultReportID = "rpt_test"
			input.Options = nil
			call, err := f.service.Raise(context.Background(), Actor{Session: f.epic}, input)
			if apiCode(err) != tc.wantCode {
				t.Fatalf("error=%v code=%q, want %q", err, apiCode(err), tc.wantCode)
			}
			if err == nil && (call.Raised.Result == nil || call.Raised.Result.WorkspaceRevision != tc.current || (tc.verification == nil && (call.Raised.Result.VerificationState != "" || call.Raised.Result.Evidence != ""))) {
				t.Fatalf("result=%+v", call.Raised.Result)
			}
		})
	}
}

func TestResultRaiseRejectsCallerOptions(t *testing.T) {
	for _, tc := range []struct {
		name      string
		options   []domain.DecisionOption
		why       string
		wantError bool
	}{
		{"empty", nil, "", false},
		{"different options", validRaiseInput().Options, "", true},
		{"matching options", []domain.DecisionOption{{Label: "Accept result", Consequence: "Accepting this result won't merge it."}, {Label: "Request changes"}}, "", true},
		{"reason", nil, "Use this", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDecisionService(t)
			f.service.store = &resultTestStore{Store: f.store, report: domain.ReportRecord{ID: "rpt_test", SessionID: f.w1, State: domain.ReportDone}, latest: domain.SessionDoneReport{ID: "rpt_test"}}
			f.service.workspaceSnapshot = func(context.Context, string, []domain.SessionWorktreeRecord) (string, error) { return "v1", nil }
			input := validRaiseInput()
			input.ResultReportID = "rpt_test"
			input.Options = tc.options
			input.RecommendWhy = tc.why
			call, err := f.service.Raise(context.Background(), Actor{Session: f.epic}, input)
			if tc.wantError {
				if apiCode(err) != "DECISION_INVALID" || len(*f.appended) != 0 {
					t.Fatalf("error=%v appended=%v", err, *f.appended)
				}
				return
			}
			if err != nil || len(call.Raised.Options) != 2 || call.Raised.Options[0].Recommended || call.Raised.Options[1].Recommended || call.Raised.Options[1].Consequence != "" {
				t.Fatalf("call=%+v err=%v", call, err)
			}
		})
	}
}

type resultParentHostStore struct {
	*resultTestStore
	child domain.SessionID
	host  string
}

func (s *resultParentHostStore) GetSession(ctx context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	rec, found, err := s.Store.GetSession(ctx, id)
	if id == s.child {
		rec.ParentHostID = s.host
	}
	return rec, found, err
}

func TestResultRaiseChecksParentHost(t *testing.T) {
	for _, tc := range []struct {
		name, host string
		self       bool
		wantCode   string
	}{
		{"remote parent", "h_other", false, "DECISION_RESULT_INVALID"},
		{"local parent", "", false, ""},
		{"explicit local parent", "h_a", false, ""},
		{"own report", "h_other", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDecisionService(t)
			base := &resultTestStore{Store: f.store, report: domain.ReportRecord{ID: "rpt_test", SessionID: f.w1, State: domain.ReportDone}, latest: domain.SessionDoneReport{ID: "rpt_test"}}
			f.service.store = &resultParentHostStore{resultTestStore: base, child: f.w1, host: tc.host}
			f.service.workspaceSnapshot = func(context.Context, string, []domain.SessionWorktreeRecord) (string, error) { return "v1", nil }
			input := validRaiseInput()
			input.ResultReportID = "rpt_test"
			input.Options = nil
			caller := f.epic
			if tc.self {
				caller = f.w1
			}
			_, err := f.service.Raise(context.Background(), Actor{Session: caller}, input)
			if apiCode(err) != tc.wantCode || (tc.wantCode != "" && len(*f.appended) != 0) {
				t.Fatalf("error=%v appended=%d, want code %q", err, len(*f.appended), tc.wantCode)
			}
		})
	}
}

func teamRequestInput() RaiseInput {
	return RaiseInput{
		Title: "Start a team for this request?", Context: "A worker asks for two workers.",
		Reference: domain.GoalStaffingDecisionReference, OriginTurnID: "turn-7",
		Options: []domain.DecisionOption{
			{Label: "Start the team", Consequence: "Two workers start.", Recommended: true},
			{Label: "Do not start", Consequence: "Nothing starts."},
		},
	}
}

func TestRaiseKeepsTheTurnOfATeamRequest(t *testing.T) {
	fixture := newDecisionService(t)
	ctx := context.Background()
	threeOptions, otherReference := teamRequestInput(), teamRequestInput()
	threeOptions.Options = append(threeOptions.Options, domain.DecisionOption{Label: "Start one", Consequence: "One worker starts."})
	otherReference.Reference = "rollout"
	for _, tc := range []struct {
		name    string
		session domain.SessionID
		input   RaiseInput
		want    string
	}{
		{name: "the orchestrator's team request", session: fixture.orch, input: teamRequestInput(), want: "turn-7"},
		{name: "a worker's", session: fixture.w1, input: teamRequestInput()},
		{name: "three options", session: fixture.orch, input: threeOptions},
		{name: "another reference", session: fixture.orch, input: otherReference},
	} {
		call, err := fixture.service.Raise(ctx, Actor{Session: tc.session}, tc.input)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		stored := getDecisionCall(t, fixture, call.ID)
		if stored.Raised.OriginTurnID != tc.want {
			t.Errorf("%s: origin turn = %q, want %q", tc.name, stored.Raised.OriginTurnID, tc.want)
		}
	}
}

func TestStaffingCallsReadsByTurnAndListsDeliveredAnswers(t *testing.T) {
	fixture := newDecisionService(t)
	ctx := context.Background()
	call, err := fixture.service.Raise(ctx, Actor{Session: fixture.orch}, teamRequestInput())
	if err != nil {
		t.Fatal(err)
	}
	other, err := fixture.service.Raise(ctx, Actor{Session: fixture.orch}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	deliverer := newTestDeliverer(fixture.store, newFakeDecisionMessenger(), "h_a")
	answer := func(option int) string {
		t.Helper()
		answered, err := fixture.service.Answer(ctx, Actor{Surface: domain.RequestSurfaceCLI}, call.ID, AnswerInput{Choice: domain.DecisionChoiceOption, Option: option})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := deliverer.RunDue(ctx); err != nil {
			t.Fatal(err)
		}
		return answered.StandingEntryID
	}
	first, second := answer(2), answer(1)

	got, err := fixture.service.StaffingCalls(ctx, []string{"turn-7", "turn-8"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Call.ID != call.ID || !slices.Equal(got[0].DeliveredEntryIDs, []string{first, second}) || got[0].Call.Option != 1 {
		t.Fatalf("by turn = %+v, want %s with %s then %s", got, call.ID, first, second)
	}
	got, err = fixture.service.StaffingCalls(ctx, nil, []string{other.ID, call.ID, "dec_missing"})
	if err != nil || len(got) != 1 || got[0].Call.ID != call.ID {
		t.Fatalf("by id = %+v, %v, want only the team request", got, err)
	}
	if got, err := fixture.service.StaffingCalls(ctx, []string{"turn-9"}, nil); err != nil || len(got) != 0 {
		t.Fatalf("unknown turn = %+v, %v", got, err)
	}
}
