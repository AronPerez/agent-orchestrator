package backlog

import (
	"context"
	"errors"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

type fakeTracker struct {
	issues []domain.Issue
	err    error
	repo   domain.TrackerRepo
	filter domain.ListFilter
}

func (f *fakeTracker) Get(context.Context, domain.TrackerID) (domain.Issue, error) {
	return domain.Issue{}, nil
}
func (f *fakeTracker) Preflight(context.Context) error { return nil }
func (f *fakeTracker) List(_ context.Context, repo domain.TrackerRepo, filter domain.ListFilter) ([]domain.Issue, error) {
	f.repo, f.filter = repo, filter
	return f.issues, f.err
}

func ticketIssue(native, title string) domain.Issue {
	return domain.Issue{
		ID: domain.TrackerID{Provider: domain.TrackerProviderGitHub, Native: native}, Title: title,
		State: domain.IssueOpen, URL: "https://example.test/" + native, Labels: []string{"bug"},
	}
}

func repoProject(origin, override string) domain.ProjectRecord {
	p := project("ao", 3, 2)
	p.RepoOriginURL = origin
	p.Config.TrackerIntake.Repo = override
	return p
}

func ticketService(tracker *fakeTracker, p domain.ProjectRecord) *Service {
	deps := Deps{Store: newFakeStore(p)}
	if tracker != nil {
		deps.Tracker = tracker
	}
	return New(deps)
}

func apiCode(err error) string {
	var target *apierr.Error
	if errors.As(err, &target) {
		return target.Code
	}
	return ""
}

func TestTicketsListsOpenIssuesOfTheProjectRepository(t *testing.T) {
	tracker := &fakeTracker{issues: []domain.Issue{
		ticketIssue("Acme/Demo#7", "Cart ignores coupons"),
		ticketIssue("Acme/Demo#8", "Search ignores filters"),
	}}
	svc := ticketService(tracker, repoProject("git@github.com:Acme/Demo.git", ""))

	got, err := svc.Tickets(context.Background(), "ao", TicketFilter{Query: "coupon", Assignee: "alice", Label: "bug"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Provider != domain.TrackerProviderGitHub || got.Repo != "Acme/Demo" {
		t.Fatalf("scope = %s %s", got.Provider, got.Repo)
	}
	if tracker.filter.State != domain.ListOpen || tracker.filter.Assignee != "alice" || len(tracker.filter.Labels) != 1 || tracker.filter.Limit != maxTickets {
		t.Fatalf("filter = %+v", tracker.filter)
	}
	if len(got.Tickets) != 1 || got.Tickets[0].ID != "github:acme/demo#7" || got.Tickets[0].Ref != "#7" {
		t.Fatalf("tickets = %+v, want only the issue matching the query, canonical", got.Tickets)
	}
}

func TestTicketsPrefersTheConfiguredRepository(t *testing.T) {
	tracker := &fakeTracker{}
	svc := ticketService(tracker, repoProject("git@github.com:fork/demo.git", "upstream/demo"))
	if _, err := svc.Tickets(context.Background(), "ao", TicketFilter{}); err != nil {
		t.Fatal(err)
	}
	if tracker.repo.Native != "upstream/demo" || tracker.repo.Provider != domain.TrackerProviderGitHub {
		t.Fatalf("repo = %+v", tracker.repo)
	}
}

// Intake reads the configured provider even with no repository override, and so
// must the picker.
func TestTicketsFollowsTheConfiguredProvider(t *testing.T) {
	tracker := &fakeTracker{}
	p := repoProject("git@gitlab.com:acme/demo.git", "")
	p.Config.TrackerIntake.Provider = domain.TrackerProviderGitHub
	if _, err := ticketService(tracker, p).Tickets(context.Background(), "ao", TicketFilter{}); err != nil {
		t.Fatal(err)
	}
	if tracker.repo.Provider != domain.TrackerProviderGitHub || tracker.repo.Native != "acme/demo" || tracker.repo.Host != "" {
		t.Fatalf("repo = %+v, want github acme/demo", tracker.repo)
	}
}

func TestTicketsSaysWhyNoneCanBeListed(t *testing.T) {
	origin := "git@github.com:acme/demo.git"
	cases := map[string]struct {
		svc     *Service
		project domain.ProjectID
		code    string
	}{
		"unknown project": {ticketService(&fakeTracker{}, repoProject(origin, "")), "missing", "PROJECT_NOT_FOUND"},
		"no repository":   {ticketService(&fakeTracker{}, repoProject("", "")), "ao", "TICKETS_NO_REPOSITORY"},
		"no credentials":  {ticketService(nil, repoProject(origin, "")), "ao", "TICKETS_UNAVAILABLE"},
		"provider failed": {ticketService(&fakeTracker{err: errors.New("401 bad token ghp_secret")}, repoProject(origin, "")), "ao", "TICKETS_UNAVAILABLE"},
	}
	for name, tc := range cases {
		_, err := tc.svc.Tickets(context.Background(), tc.project, TicketFilter{})
		if apiCode(err) != tc.code {
			t.Errorf("%s: code = %q (%v), want %s", name, apiCode(err), err, tc.code)
		}
	}
}

// A short id means the repository the project had when the task was queued, so
// it is written down in full then.
func TestEnqueueStoresTheCanonicalIssueID(t *testing.T) {
	svc := ticketService(nil, repoProject("git@github.com:Acme/Demo.git", ""))
	for raw, want := range map[domain.IssueID]domain.IssueID{"12": "github:acme/demo#12", "SKY-9": "SKY-9", "": ""} {
		task, _, err := svc.Enqueue(context.Background(), EnqueueInput{ProjectID: "ao", Prompt: "do it", IssueID: raw, Priority: domain.BacklogNormal})
		if err != nil || task.IssueID != want {
			t.Errorf("issue %q stored as %q (%v), want %q", raw, task.IssueID, err, want)
		}
	}
}

func TestTicketsFromLinearNeedNoRepository(t *testing.T) {
	tracker := &fakeTracker{issues: []domain.Issue{{
		ID: domain.TrackerID{Provider: domain.TrackerProviderLinear, Native: "ABC-1"}, Title: "Fix it", Priority: "high",
	}}}
	svc := ticketService(tracker, repoProject("", ""))

	got, err := svc.Tickets(context.Background(), "ao", TicketFilter{Source: domain.TrackerProviderLinear, Team: "ABC"})
	if err != nil {
		t.Fatal(err)
	}
	if tracker.repo.Provider != domain.TrackerProviderLinear || tracker.repo.Native != "ABC" || tracker.repo.Project != "ao" {
		t.Fatalf("repo = %+v", tracker.repo)
	}
	if len(got.Tickets) != 1 || got.Tickets[0].ID != "linear:ABC-1" || got.Tickets[0].Ref != "ABC-1" || got.Tickets[0].Priority != "high" {
		t.Fatalf("tickets = %+v", got.Tickets)
	}
	failing := ticketService(&fakeTracker{err: errors.New("connector is not connected")}, repoProject("", ""))
	if _, err := failing.Tickets(context.Background(), "ao", TicketFilter{Source: domain.TrackerProviderLinear}); apiCode(err) != "TICKETS_LINEAR_NOT_CONNECTED" {
		t.Fatalf("code = %q (%v)", apiCode(err), err)
	}
}
