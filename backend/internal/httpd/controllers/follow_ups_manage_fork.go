package controllers

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/orchestratorevent"
)

// ListProjectFollowUpsQuery chooses whether the orchestrator's own follow-ups are listed.
type ListProjectFollowUpsQuery struct {
	Own bool `query:"own,omitempty" description:"Include the open follow-ups the orchestrator set for itself. Each says so in requestedBy."`
}

// CreateProjectFollowUpRequest sets a reminder (dueAt), a pull request watch (pr and event) or a worker watch (workerId and event).
type CreateProjectFollowUpRequest struct {
	Instruction string     `json:"instruction" maxLength:"1000" description:"What to remind the user of, or what to do when the watch fires."`
	DueAt       *time.Time `json:"dueAt,omitempty" description:"Reminder only: when it is due, at most 30 days from now."`
	PR          string     `json:"pr,omitempty" maxLength:"300" description:"The GitHub pull request to watch, as owner/repo#12 or its link."`
	WorkerID    string     `json:"workerId,omitempty" description:"The worker session to watch."`
	Event       string     `json:"event,omitempty" enum:"done,blocked,silent,addressed,review_requested,new_commits,ci_finished,closed,needs_user" description:"What the watch waits for: done, blocked or silent of a worker, any other of a pull request."`
}

// EditProjectFollowUpRequest changes the fields it has.
type EditProjectFollowUpRequest struct {
	Instruction *string    `json:"instruction,omitempty" maxLength:"1000"`
	DueAt       *time.Time `json:"dueAt,omitempty" description:"Reminder only: its new time, at most 30 days from now."`
	Event       *string    `json:"event,omitempty" enum:"done,blocked,silent,addressed,review_requested,new_commits,ci_finished,closed,needs_user" description:"Watch only: what it waits for. Only what happens after the change counts."`
}

func (c *FollowUpsController) createProject(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, "POST", "/api/v1/projects/{id}/follow-ups")
		return
	}
	var req CreateProjectFollowUpRequest
	if !decodeFollowUp(w, r, &req) {
		return
	}
	in := orchestratorevent.ProjectFollowUpInput{PR: req.PR, WorkerID: domain.SessionID(req.WorkerID), Event: req.Event, Instruction: req.Instruction}
	if req.DueAt != nil {
		in.At = *req.DueAt
	}
	f, err := c.Svc.CreateProject(r.Context(), domain.ProjectID(chi.URLParam(r, "id")), in)
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "FOLLOW_UP_CREATE_FAILED", "Unable to set the follow-up")
		return
	}
	envelope.WriteJSON(w, http.StatusCreated, followUpResponse(f))
}

func (c *FollowUpsController) editProject(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, "PATCH", "/api/v1/projects/{id}/follow-ups/{followUpId}")
		return
	}
	var req EditProjectFollowUpRequest
	if !decodeFollowUp(w, r, &req) {
		return
	}
	f, err := c.Svc.EditProject(r.Context(), domain.ProjectID(chi.URLParam(r, "id")), chi.URLParam(r, "followUpId"),
		orchestratorevent.FollowUpEdit{Instruction: req.Instruction, At: req.DueAt, Event: req.Event})
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "FOLLOW_UP_EDIT_FAILED", "Unable to change the follow-up")
		return
	}
	envelope.WriteJSON(w, http.StatusOK, followUpResponse(f))
}

func decodeFollowUp(w http.ResponseWriter, r *http.Request, req any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(req); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return false
	}
	return true
}
