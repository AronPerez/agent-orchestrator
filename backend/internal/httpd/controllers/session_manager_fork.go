package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
)

// SessionManagerService changes who a session reports to.
type SessionManagerService interface {
	Change(ctx context.Context, worker, manager domain.SessionID) (domain.ManagerChanged, error)
}

// SessionManagerController owns the route that changes a session's manager.
type SessionManagerController struct {
	Svc SessionManagerService
}

// Register mounts the route on r.
func (c *SessionManagerController) Register(r chi.Router) {
	r.Put("/sessions/{sessionId}/manager", c.change)
}

// ChangeSessionManagerRequest names the session a worker reports to from now on.
type ChangeSessionManagerRequest struct {
	ManagerSessionID *string `json:"managerSessionId" required:"true" description:"Open worker or orchestrator of the same project. null goes back to the session that started it."`
}

// ChangeSessionManagerResponse is the stored manager and the one before it.
type ChangeSessionManagerResponse struct {
	ManagerSessionID *string `json:"managerSessionId" required:"true" description:"null when the session reports to the one that started it."`
	// PreviousManagerSessionID is what to send to undo the change.
	PreviousManagerSessionID *string `json:"previousManagerSessionId" required:"true" description:"Send this to undo the change."`
}

func (c *SessionManagerController) change(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, "PUT", "/api/v1/sessions/{sessionId}/manager")
		return
	}
	var req struct {
		ManagerSessionID json.RawMessage `json:"managerSessionId"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	var manager *string
	err := dec.Decode(&req)
	if err == nil && req.ManagerSessionID != nil {
		err = json.Unmarshal(req.ManagerSessionID, &manager)
	}
	if err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	if req.ManagerSessionID == nil || (manager != nil && strings.TrimSpace(*manager) == "") {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "MANAGER_REQUIRED", "Name a manager, or send null to go back to the session that started this one.", nil)
		return
	}
	id := domain.SessionID("")
	if manager != nil {
		id = domain.SessionID(strings.TrimSpace(*manager))
	}
	changed, err := c.Svc.Change(r.Context(), domain.SessionID(chi.URLParam(r, "sessionId")), id)
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "SESSION_MANAGER_FAILED", "Unable to change the manager")
		return
	}
	envelope.WriteJSON(w, http.StatusOK, ChangeSessionManagerResponse{
		ManagerSessionID: idOrNull(changed.Manager), PreviousManagerSessionID: idOrNull(changed.Previous),
	})
}

func idOrNull(id domain.SessionID) *string {
	if id == "" {
		return nil
	}
	s := string(id)
	return &s
}
