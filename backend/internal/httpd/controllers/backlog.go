package controllers

import (
	"context"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	backlogsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/backlog"
)

// BacklogService defines the project-backlog operations exposed over HTTP.
type BacklogService interface {
	Enqueue(context.Context, backlogsvc.EnqueueInput) (domain.BacklogTask, int, error)
	List(context.Context, domain.BacklogFilter) ([]domain.BacklogTask, error)
	QueuePosition(context.Context, domain.BacklogTask) (int, error)
	Remove(context.Context, domain.BacklogTaskID) error
	Bump(context.Context, domain.BacklogTaskID, *domain.BacklogPriority) (domain.BacklogTask, int, error)
	Slots(context.Context, domain.ProjectID) (used, limit int, err error)
	Hold(context.Context, domain.ProjectID) (*domain.BacklogHold, error)
	Tickets(context.Context, domain.ProjectID, backlogsvc.TicketFilter) (backlogsvc.TicketList, error)
}

// CallerTurns names the turn that a session's own command, or its team request, counts for.
type CallerTurns interface {
	CallerTurnID(context.Context, domain.SessionID) string
	TeamRequestTurnID(context.Context, domain.SessionID) string
}

// BacklogController serves the project backlog routes.
type BacklogController struct {
	Svc   BacklogService
	Turns CallerTurns
}

// Register mounts the backlog routes on r.
func (c *BacklogController) Register(r chi.Router) {
	r.Get("/backlog", c.list)
	r.Post("/projects/{id}/backlog", c.enqueue)
	r.Get("/projects/{id}/tickets", c.tickets)
	r.Delete("/backlog/{taskId}", c.remove)
	r.Post("/backlog/{taskId}/bump", c.bump)
}

func (c *BacklogController) enqueue(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/projects/{id}/backlog")
		return
	}
	var req EnqueueBacklogTaskRequest
	if err := decodeJSONStrict(r, &req); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	if !validClientRequestID(req.ClientRequestID) {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "INVALID_CLIENT_REQUEST_ID", "clientRequestId must be 1-128 visible characters", nil)
		return
	}
	maxDurationSeconds := int64((time.Duration(1<<63 - 1)) / time.Second)
	if req.ExpiresInSeconds < 0 || req.ExpiresInSeconds > maxDurationSeconds {
		envelope.WriteError(w, r, apierr.Invalid("BACKLOG_EXPIRY_INVALID", "Expiry is too large.", nil))
		return
	}
	priority, err := domain.ParseBacklogPriority(req.Priority)
	if err != nil {
		envelope.WriteError(w, r, apierr.Invalid("BACKLOG_PRIORITY_INVALID", "Priority must be urgent, high, normal or low.", nil))
		return
	}
	createdBy := caller.From(r.Context())
	originTurn := ""
	if c.Turns != nil {
		originTurn = c.Turns.CallerTurnID(r.Context(), domain.SessionID(createdBy))
	}
	task, position, err := c.Svc.Enqueue(r.Context(), backlogsvc.EnqueueInput{
		ProjectID: domain.ProjectID(chi.URLParam(r, "id")), Name: req.Name, Prompt: req.Prompt,
		IssueID: domain.IssueID(req.IssueID), Harness: domain.AgentHarness(req.Harness), Model: req.Model,
		Effort: req.Effort, Priority: priority, ExpiresIn: time.Duration(req.ExpiresInSeconds) * time.Second,
		CreatedBy: createdBy, StartIfAvailable: req.StartIfAvailable, OriginTurnID: originTurn,
		ClientRequestID: req.ClientRequestID,
	})
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	response := BacklogTaskEnvelope{Task: backlogTaskResponse(task, position), Position: position}
	if slots, err := c.slots(r.Context(), task.ProjectID); err == nil {
		response.Slots = &slots
	}
	envelope.WriteJSON(w, http.StatusCreated, response)
}

func (c *BacklogController) tickets(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/projects/{id}/tickets")
		return
	}
	query := r.URL.Query()
	source := query.Get("source")
	if source != "" && source != string(domain.TrackerProviderLinear) {
		envelope.WriteError(w, r, apierr.Invalid("TICKETS_SOURCE_INVALID", "Source must be linear or left empty.", nil))
		return
	}
	list, err := c.Svc.Tickets(r.Context(), domain.ProjectID(chi.URLParam(r, "id")), backlogsvc.TicketFilter{
		Query: query.Get("q"), Assignee: query.Get("assignee"), Label: query.Get("label"),
		Source: domain.TrackerProvider(source), Team: query.Get("team"),
	})
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	response := ListProjectTicketsResponse{Provider: string(list.Provider), Repo: list.Repo, Tickets: make([]TicketResponse, 0, len(list.Tickets))}
	for _, ticket := range list.Tickets {
		response.Tickets = append(response.Tickets, TicketResponse{
			ID: string(ticket.ID), Ref: ticket.Ref, Title: ticket.Title, URL: ticket.URL,
			Labels: append([]string{}, ticket.Labels...), Assignees: append([]string{}, ticket.Assignees...), Priority: ticket.Priority,
		})
	}
	envelope.WriteJSON(w, http.StatusOK, response)
}

func (c *BacklogController) list(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/backlog")
		return
	}
	filter := domain.BacklogFilter{Limit: domain.BacklogPageSize + 1}
	if raw := r.URL.Query().Get("offset"); raw != "" {
		offset, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || offset < 0 || offset > math.MaxInt64-domain.BacklogPageSize {
			envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_QUERY", "offset must be a non-negative page offset", nil)
			return
		}
		filter.Offset = offset
	}
	projectID := strings.TrimSpace(r.URL.Query().Get("project"))
	if projectID != "" {
		project := domain.ProjectID(projectID)
		filter.ProjectID = &project
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("status")); raw != "" {
		status := domain.BacklogTaskStatus(strings.ToLower(raw))
		if !status.Valid() {
			envelope.WriteError(w, r, apierr.Invalid("BACKLOG_STATUS_INVALID", "Status must be queued, starting, running, finished, failed, removed or expired.", nil))
			return
		}
		filter.Status = &status
		filter.IncludeHistory = true
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("all")); raw != "" {
		all, err := strconv.ParseBool(raw)
		if err != nil {
			envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_QUERY", "all must be true or false", nil)
			return
		}
		filter.IncludeHistory = filter.IncludeHistory || all
	}
	if turns := r.URL.Query()["originTurnId"]; len(turns) > 0 {
		filter.OriginTurnIDs, filter.IncludeHistory = turns, true
	}
	tasks, err := c.Svc.List(r.Context(), filter)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	var nextOffset *int64
	if len(tasks) > domain.BacklogPageSize {
		tasks = tasks[:domain.BacklogPageSize]
		next := filter.Offset + domain.BacklogPageSize
		nextOffset = &next
	}
	positions := make(map[domain.ProjectID]int)
	items := make([]BacklogTaskResponse, 0, len(tasks))
	projects := make(map[domain.ProjectID]struct{})
	for _, task := range tasks {
		projects[task.ProjectID] = struct{}{}
		position := 0
		if task.Status == domain.BacklogQueued {
			previous, seen := positions[task.ProjectID]
			position = previous + 1
			if (filter.Offset > 0 && !seen) || filter.OriginTurnIDs != nil {
				position, err = c.Svc.QueuePosition(r.Context(), task)
				if err != nil {
					envelope.WriteError(w, r, err)
					return
				}
			}
			positions[task.ProjectID] = position
		}
		items = append(items, backlogTaskResponse(task, position))
	}
	if filter.ProjectID != nil {
		projects[*filter.ProjectID] = struct{}{}
	}
	projectIDs := make([]string, 0, len(projects))
	for project := range projects {
		projectIDs = append(projectIDs, string(project))
	}
	sort.Strings(projectIDs)
	summaries := make([]BacklogProjectResponse, 0, len(projectIDs))
	for _, id := range projectIDs {
		slots, err := c.slots(r.Context(), domain.ProjectID(id))
		if err != nil {
			envelope.WriteError(w, r, err)
			return
		}
		hold, err := c.Svc.Hold(r.Context(), domain.ProjectID(id))
		if err != nil {
			envelope.WriteError(w, r, err)
			return
		}
		summary := BacklogProjectResponse{ProjectID: id, Slots: slots}
		if hold != nil {
			summary.Hold = &BacklogHoldResponse{Reason: string(hold.Reason), Message: hold.Message, Harness: string(hold.Harness), ResetsAt: hold.ResetsAt}
		}
		summaries = append(summaries, summary)
	}
	envelope.WriteJSON(w, http.StatusOK, ListBacklogTasksResponse{Tasks: items, Projects: summaries, NextOffset: nextOffset})
}

func (c *BacklogController) remove(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodDelete, "/api/v1/backlog/{taskId}")
		return
	}
	if err := c.Svc.Remove(r.Context(), domain.BacklogTaskID(chi.URLParam(r, "taskId"))); err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c *BacklogController) bump(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/backlog/{taskId}/bump")
		return
	}
	var req BumpBacklogTaskRequest
	if err := decodeJSONStrict(r, &req); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	var priority *domain.BacklogPriority
	if req.Priority != nil {
		parsed, err := domain.ParseBacklogPriority(*req.Priority)
		if err != nil {
			envelope.WriteError(w, r, apierr.Invalid("BACKLOG_PRIORITY_INVALID", "Priority must be urgent, high, normal or low.", nil))
			return
		}
		priority = &parsed
	}
	task, position, err := c.Svc.Bump(r.Context(), domain.BacklogTaskID(chi.URLParam(r, "taskId")), priority)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, BacklogTaskEnvelope{Task: backlogTaskResponse(task, position), Position: position})
}

func (c *BacklogController) slots(ctx context.Context, projectID domain.ProjectID) (BacklogSlotsResponse, error) {
	used, limit, err := c.Svc.Slots(ctx, projectID)
	return BacklogSlotsResponse{Used: used, Limit: limit}, err
}

func backlogTaskResponse(task domain.BacklogTask, position int) BacklogTaskResponse {
	response := BacklogTaskResponse{
		ID: string(task.ID), ProjectID: string(task.ProjectID), Name: task.Name, Prompt: task.Prompt,
		IssueID: string(task.IssueID), Harness: string(task.Harness), Model: task.Model, Effort: task.Effort,
		Priority: task.Priority.String(), Status: string(task.Status), Position: position,
		AttemptCount: task.AttemptCount, NotBefore: task.NotBefore, StartedAt: task.StartedAt,
		FinishedAt: task.FinishedAt, ExpiresAt: task.ExpiresAt, ErrorMessage: task.ErrorMessage,
		CreatedBy: task.CreatedBy, CreatedAt: task.CreatedAt, UpdatedAt: task.UpdatedAt, OriginTurnID: task.OriginTurnID,
	}
	if task.SessionID != nil {
		response.SessionID = string(*task.SessionID)
	}
	return response
}
