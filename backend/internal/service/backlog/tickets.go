package backlog

import (
	"context"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/trackerref"
)

// maxTickets bounds one listing. The search narrows what was read, so a very
// large repository is searched among its first maxTickets matches only.
const maxTickets = 100

// TicketFilter narrows the open tickets offered for queuing.
type TicketFilter struct {
	// Query matches the title or the ticket number, ignoring case.
	Query    string
	Assignee string
	Label    string
	// Source is linear, or empty for the project's own repository.
	Source domain.TrackerProvider
	// Team narrows Linear to one team; ignored for a repository.
	Team string
}

// Ticket is one open tracker issue that can be queued.
type Ticket struct {
	// ID is the canonical issue id to queue.
	ID        domain.IssueID
	Ref       string
	Title     string
	URL       string
	Labels    []string
	Assignees []string
	// Priority is the band the tracker suggests, empty when it has none.
	Priority string
}

// TicketList is a project's open tickets and where they were read from.
type TicketList struct {
	Provider domain.TrackerProvider
	Repo     string
	Tickets  []Ticket
}

// Tickets lists the open issues of a project's tracker repository: the one
// issue intake is configured with, otherwise the git origin.
func (s *Service) Tickets(ctx context.Context, projectID domain.ProjectID, filter TicketFilter) (TicketList, error) {
	project, ok, err := s.store.GetProject(ctx, string(projectID))
	if err != nil {
		return TicketList{}, err
	}
	if !ok || !project.ArchivedAt.IsZero() {
		return TicketList{}, apierr.NotFound("PROJECT_NOT_FOUND", "Project "+string(projectID)+" was not found.")
	}
	var repo domain.TrackerRepo
	var unavailable *apierr.Error
	if filter.Source == domain.TrackerProviderLinear {
		repo = domain.TrackerRepo{Provider: filter.Source, Native: strings.TrimSpace(filter.Team)}
		unavailable = apierr.Unavailable("TICKETS_LINEAR_NOT_CONNECTED", "Linear could not be read. Add the Linear connector in Settings, Connectors, and sign in on this machine.")
	} else {
		if repo, ok = ticketRepo(project); !ok {
			return TicketList{}, apierr.Conflict("TICKETS_NO_REPOSITORY", "This project has no GitHub or GitLab repository to read tickets from.", nil)
		}
		unavailable = apierr.Unavailable("TICKETS_UNAVAILABLE", "Tickets could not be read. Check that you are signed in to "+string(repo.Provider)+" on this machine.")
	}
	if s.tracker == nil {
		return TicketList{}, unavailable
	}
	repo.Project = projectID
	query := domain.ListFilter{State: domain.ListOpen, Assignee: strings.TrimSpace(filter.Assignee), Limit: maxTickets}
	if label := strings.TrimSpace(filter.Label); label != "" {
		query.Labels = []string{label}
	}
	issues, err := s.tracker.List(ctx, repo, query)
	if err != nil {
		// The provider's message may quote the request; it is logged, not returned.
		s.logger.Warn("backlog: list tickets failed", "project", projectID, "repo", repo.Native, "err", err)
		return TicketList{}, unavailable
	}
	list := TicketList{Provider: repo.Provider, Repo: repo.Native, Tickets: []Ticket{}}
	needle := strings.ToLower(strings.TrimSpace(filter.Query))
	for _, issue := range issues {
		ref := issue.ID.Native
		if at := strings.LastIndex(ref, "#"); at >= 0 {
			ref = ref[at:]
		}
		if needle != "" && !strings.Contains(strings.ToLower(ref+" "+issue.Title), needle) {
			continue
		}
		list.Tickets = append(list.Tickets, Ticket{
			ID: trackerref.Canonical(issue.ID), Ref: ref, Title: issue.Title, URL: issue.URL,
			Labels: issue.Labels, Assignees: issue.Assignees, Priority: issue.Priority,
		})
	}
	return list, nil
}

// ticketRepo follows intake's scope rules: a configured provider or repository
// wins over what the git origin says.
func ticketRepo(project domain.ProjectRecord) (domain.TrackerRepo, bool) {
	repo, ok := trackerref.RepositoryFromOrigin(project.RepoOriginURL)
	intake := project.Config.TrackerIntake
	if intake.Provider != "" && intake.Provider != repo.Provider {
		repo.Provider = intake.Provider
		if repo.Provider == domain.TrackerProviderGitHub {
			repo.Host = ""
		}
	}
	if override := strings.TrimSpace(intake.Repo); override != "" {
		repo.Native = override
		ok = true
	}
	if repo.Provider == "" {
		repo.Provider = domain.TrackerProviderGitHub
	}
	return repo, ok
}
