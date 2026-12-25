package controllers

import (
	"context"
	"net/http"
	"slices"
	"strconv"

	"github.com/go-chi/chi/v5"

	sessioncaller "github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	swarmsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/swarm"
)

// SwarmRecord lists the swarm records and notes the Stop presses that end them.
type SwarmRecord interface {
	List(ctx context.Context, caller domain.SessionID, filter domain.SwarmFilter) ([]domain.Swarm, error)
	Press(ctx context.Context, by, session domain.SessionID, press swarmsvc.Press) (undo func())
}

// SwarmsController serves the swarm records, which no route writes.
type SwarmsController struct {
	Svc SwarmRecord
}

// Register mounts the swarm routes.
func (c *SwarmsController) Register(r chi.Router) {
	r.Get("/swarms", c.list)
}

func (c *SwarmsController) list(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, "GET", "/api/v1/swarms")
		return
	}
	query := r.URL.Query()
	filter := domain.SwarmFilter{
		ProjectID:       domain.ProjectID(query.Get("projectId")),
		SessionID:       domain.SessionID(query.Get("sessionId")),
		ClientMessageID: query.Get("clientMessageId"),
		State:           domain.SwarmState(query.Get("state")),
	}
	if filter.State != "" && !slices.Contains([]domain.SwarmState{domain.SwarmOpen, domain.SwarmDone, domain.SwarmFailed, domain.SwarmStopped}, filter.State) {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "INVALID_STATE", "state must be open, done, failed or stopped", nil)
		return
	}
	if raw := query.Get("limit"); raw != "" {
		limit, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || limit < 1 {
			envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "INVALID_LIMIT", "limit must be a positive integer", nil)
			return
		}
		filter.Limit = limit
	}
	swarms, err := c.Svc.List(r.Context(), domain.SessionID(sessioncaller.From(r.Context())), filter)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, SwarmListResponse{Swarms: swarms})
}

// noteStop records a Stop press before it acts. The returned call takes that
// back, and is made only if the press did not work.
func noteStop(r *http.Request, record SwarmRecord, session domain.SessionID, press swarmsvc.Press) (undo func()) {
	if record == nil {
		return func() {}
	}
	return record.Press(r.Context(), domain.SessionID(sessioncaller.From(r.Context())), session, press)
}
