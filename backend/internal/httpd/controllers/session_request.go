package controllers

import (
	"context"
	"net/http"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
)

type sessionRequestFinder interface {
	FindByClientRequest(ctx context.Context, clientRequestID string) (domain.Session, bool, error)
}

// sessionRequest tells an app that lost the answer to its send which session
// that send started. It only reads: an unknown request stays free to use.
func (c *SessionsController) sessionRequest(w http.ResponseWriter, r *http.Request) {
	finder, ok := c.Svc.(sessionRequestFinder)
	if !ok {
		apispec.NotImplemented(w, r, "GET", "/api/v1/session-requests")
		return
	}
	id := r.URL.Query().Get("clientRequestId")
	if id == "" || !validClientRequestID(id) {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "INVALID_CLIENT_REQUEST_ID", "clientRequestId must be 1-128 visible characters", nil)
		return
	}
	session, found, err := finder.FindByClientRequest(r.Context(), id)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	response := SessionRequestResponse{}
	if found {
		view := sessionView(r, c.HostID, session)
		response.Session = &view
	}
	envelope.WriteJSON(w, http.StatusOK, response)
}
