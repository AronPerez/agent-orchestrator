package controllers

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	prwatchsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/prwatch"
)

// PRWatchService sets, lists and removes a session's pull request watches.
type PRWatchService interface {
	Watch(ctx context.Context, session domain.SessionID, ref, say string) (prwatchsvc.WatchResult, error)
	List(ctx context.Context, session domain.SessionID, all bool) ([]domain.PRWatch, error)
	Remove(ctx context.Context, session domain.SessionID, id string) error
}

// PRWatchesController serves the pull request watch routes.
type PRWatchesController struct{ Svc PRWatchService }

// Register mounts the pull request watch routes on r.
func (c *PRWatchesController) Register(r chi.Router) {
	r.Post("/sessions/{sessionId}/pr-watches", c.create)
	r.Get("/sessions/{sessionId}/pr-watches", c.list)
	r.Delete("/sessions/{sessionId}/pr-watches/{watchId}", c.remove)
}

func (c *PRWatchesController) create(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/sessions/{sessionId}/pr-watches")
		return
	}
	var in CreatePRWatchRequest
	if err := decodeJSONStrict(r, &in); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	res, err := c.Svc.Watch(r.Context(), sessionID(r), in.PR, in.Say)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	out := CreatePRWatchResponse{PRURL: res.PR.URL, PRNumber: res.PR.Number, PRState: string(res.State), Replaced: res.Replaced}
	status := http.StatusOK
	if res.Watch != nil {
		watch := prWatchResponse(*res.Watch)
		out.Watch = &watch
		status = http.StatusCreated
	}
	envelope.WriteJSON(w, status, out)
}

func (c *PRWatchesController) list(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/sessions/{sessionId}/pr-watches")
		return
	}
	watches, err := c.Svc.List(r.Context(), sessionID(r), r.URL.Query().Get("all") == "true")
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	out := ListPRWatchesResponse{Watches: make([]PRWatchResponse, len(watches))}
	for i, watch := range watches {
		out.Watches[i] = prWatchResponse(watch)
	}
	envelope.WriteJSON(w, http.StatusOK, out)
}

func (c *PRWatchesController) remove(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodDelete, "/api/v1/sessions/{sessionId}/pr-watches/{watchId}")
		return
	}
	if err := c.Svc.Remove(r.Context(), sessionID(r), chi.URLParam(r, "watchId")); err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func prWatchResponse(w domain.PRWatch) PRWatchResponse {
	return PRWatchResponse{
		ID: w.ID, SessionID: w.SessionID, PRURL: w.PRURL, PRNumber: w.PRNumber, Say: w.Say,
		CreatedAt: w.CreatedAt, ExpiresAt: w.ExpiresAt, FiredAt: w.FiredAt,
		Outcome: string(w.Outcome), Delivery: string(w.Delivery), DeliveredTo: w.DeliveredTo,
		DeliveredAt: w.DeliveredAt, DeliveryFallback: w.DeliveryFallback,
	}
}
