package controllers

import (
	"context"
	"net/http"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/workersuggest"
)

// WorkerSuggester proposes workers for a goal in a project.
type WorkerSuggester interface {
	Available(ctx context.Context, id domain.ProjectID) bool
	Suggest(ctx context.Context, id domain.ProjectID, goal string) ([]workersuggest.Worker, error)
}

func (c *ProjectsController) suggestWorkers(w http.ResponseWriter, r *http.Request) {
	if c.Suggestions == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/projects/{id}/worker-suggestions")
		return
	}
	var in SuggestWorkersRequest
	if err := decodeJSONStrict(r, &in); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	workers, err := c.Suggestions.Suggest(r.Context(), projectID(r), in.Goal)
	if err != nil {
		if r.Context().Err() != nil && errors.Is(err, context.Canceled) {
			return
		}
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, SuggestWorkersResponse{Workers: workers})
}
