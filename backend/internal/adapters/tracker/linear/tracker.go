// Package linear reads Linear issues through the user's Linear connector: the
// MCP server they signed in to under Settings, Connectors. It calls only the
// two tools that read, list_issues and get_issue.
package linear

import (
	"context"
	"encoding/json"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

const (
	preset = "linear"
	// maxPage is the most list_issues returns at once. Closed issues are dropped
	// after reading, so a full page is read to leave enough open ones.
	maxPage = 250
)

var listFields = []string{"id", "title", "url", "priority", "statusType", "labels", "assignee"}

// Caller runs one tool, for a project, on the user's connector of a preset kind.
type Caller interface {
	CallPreset(ctx context.Context, projectID, presetID, tool string, args map[string]any) (string, error)
}

// Tracker is a ports.Tracker over the Linear connector. TrackerRepo.Native is a
// team key or name, empty for every team.
type Tracker struct{ caller Caller }

var _ ports.Tracker = (*Tracker)(nil)

// New returns a Linear tracker.
func New(caller Caller) *Tracker { return &Tracker{caller: caller} }

type issue struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	URL         string `json:"url"`
	Priority    struct {
		Value int `json:"value"`
	} `json:"priority"`
	StatusType string   `json:"statusType"`
	Labels     []string `json:"labels"`
	Assignee   string   `json:"assignee"`
}

// Get returns one issue with its description.
func (t *Tracker) Get(ctx context.Context, id domain.TrackerID) (domain.Issue, error) {
	var got issue
	if err := t.call(ctx, id.Project, "get_issue", map[string]any{"id": id.Native, "fields": append([]string{"description"}, listFields...)}, &got); err != nil {
		return domain.Issue{}, err
	}
	if got.ID == "" {
		return domain.Issue{}, errors.New("linear: get_issue returned no issue")
	}
	return toDomain(got), nil
}

// List returns a team's issues, newest change first.
func (t *Tracker) List(ctx context.Context, repo domain.TrackerRepo, filter domain.ListFilter) ([]domain.Issue, error) {
	args := map[string]any{"limit": maxPage, "fields": listFields, "orderBy": "updatedAt"}
	if repo.Native != "" {
		args["team"] = repo.Native
	}
	if filter.Assignee != "" {
		args["assignee"] = filter.Assignee
	}
	if len(filter.Labels) > 0 {
		args["label"] = filter.Labels[0]
	}
	var page struct {
		Issues []issue `json:"issues"`
	}
	if err := t.call(ctx, repo.Project, "list_issues", args, &page); err != nil {
		return nil, err
	}
	issues := make([]domain.Issue, 0, len(page.Issues))
	for _, raw := range page.Issues {
		next := toDomain(raw)
		closed := next.State == domain.IssueDone || next.State == domain.IssueCancelled
		if (filter.State == domain.ListOpen && closed) || (filter.State == domain.ListClosed && !closed) {
			continue
		}
		issues = append(issues, next)
		if filter.Limit > 0 && len(issues) == filter.Limit {
			break
		}
	}
	return issues, nil
}

// Preflight does nothing: whether the connector is signed in is its own status.
func (t *Tracker) Preflight(context.Context) error { return nil }

func (t *Tracker) call(ctx context.Context, project domain.ProjectID, tool string, args map[string]any, out any) error {
	text, err := t.caller.CallPreset(ctx, string(project), preset, tool, args)
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(text), out); err != nil {
		// The text is ticket content or an error written for an agent: not quoted.
		return errors.Errorf("linear: %s answered with something other than JSON: %w", tool, err)
	}
	return nil
}

func toDomain(raw issue) domain.Issue {
	out := domain.Issue{
		ID:       domain.TrackerID{Provider: domain.TrackerProviderLinear, Native: raw.ID},
		Title:    raw.Title,
		Body:     raw.Description,
		URL:      raw.URL,
		Labels:   raw.Labels,
		State:    domain.IssueOpen,
		Priority: priorities[raw.Priority.Value],
	}
	if raw.Assignee != "" {
		out.Assignees = []string{raw.Assignee}
	}
	switch raw.StatusType {
	case "started":
		out.State = domain.IssueInProgress
	case "completed":
		out.State = domain.IssueDone
	case "canceled", "duplicate":
		out.State = domain.IssueCancelled
	}
	return out
}

// Linear: 0 none, 1 urgent, 2 high, 3 medium, 4 low. Medium is the normal band.
var priorities = map[int]string{1: "urgent", 2: "high", 3: "normal", 4: "low"}
