package controllers

import (
	"context"
	"net/http"
	"slices"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	sessioncaller "github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	swarmsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/swarm"
)

// SwarmRecord lists the swarm records and notes the Stop presses that end them.
type SwarmRecord interface {
	List(ctx context.Context, caller domain.SessionID, filter domain.SwarmFilter, cursor string) (domain.SwarmPage, error)
	Get(ctx context.Context, caller domain.SessionID, project domain.ProjectID, id string) (domain.Swarm, error)
	Feed(ctx context.Context, caller domain.SessionID, project domain.ProjectID, id, cursor string, limit int64) (domain.SwarmFeed, error)
	Press(ctx context.Context, by, session domain.SessionID, press swarmsvc.Press) (undo func())
	TurnlessWork(ctx context.Context, sessionIDs []string) (domain.TurnlessWork, error)
}

// SwarmsController serves the swarm records, which no route writes.
type SwarmsController struct {
	Svc SwarmRecord
}

// Register mounts the swarm routes.
func (c *SwarmsController) Register(r chi.Router) {
	r.Get("/swarms", c.list)
	r.Get("/swarms/{swarmId}", c.get)
	r.Get("/swarms/{swarmId}/feed", c.feed)
}

func (c *SwarmsController) get(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, "GET", "/api/v1/swarms/{swarmId}")
		return
	}
	swarm, err := c.Svc.Get(r.Context(), readingSession(r),
		domain.ProjectID(r.URL.Query().Get("projectId")), chi.URLParam(r, "swarmId"))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, SwarmResponse{Swarm: swarm})
}

func (c *SwarmsController) feed(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, "GET", "/api/v1/swarms/{swarmId}/feed")
		return
	}
	query := r.URL.Query()
	var limit int64
	if raw := query.Get("limit"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 1 || parsed > swarmsvc.MaxFeedPageSize {
			envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "INVALID_LIMIT", "limit must be between 1 and 200", nil)
			return
		}
		limit = parsed
	}
	feed, err := c.Svc.Feed(r.Context(), readingSession(r), domain.ProjectID(query.Get("projectId")),
		chi.URLParam(r, "swarmId"), query.Get("cursor"), limit)
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, SwarmFeedResponse{Entries: feed.Entries, NextCursor: feed.NextCursor, Gaps: feed.Gaps})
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
		Query:           query.Get("q"),
		WorkerSessionID: domain.SessionID(query.Get("workerSessionId")),
	}
	if filter.State != "" && !slices.Contains([]domain.SwarmState{domain.SwarmOpen, domain.SwarmDone, domain.SwarmFailed, domain.SwarmStopped, domain.SwarmActive}, filter.State) {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "INVALID_STATE", "state must be open, done, failed, stopped or active", nil)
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
	page, err := c.Svc.List(r.Context(), readingSession(r), filter, query.Get("cursor"))
	if err != nil {
		envelope.WriteError(w, r, err)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, SwarmListResponse{Swarms: page.Swarms, NextCursor: page.NextCursor, Total: page.Total})
}

// readingSession is the calling session whose project bounds a read. A token
// limited to projects reads the project it names, so it has no such session.
func readingSession(r *http.Request) domain.SessionID {
	if grant := access.CallerFrom(r.Context()).Grant; grant != nil && len(grant.Projects) > 0 {
		return ""
	}
	return domain.SessionID(sessioncaller.From(r.Context()))
}

// noteStop records a Stop press before it acts. The returned call takes that
// back, and is made only if the press did not work.
func noteStop(r *http.Request, record SwarmRecord, session domain.SessionID, press swarmsvc.Press) (undo func()) {
	if record == nil {
		return func() {}
	}
	return record.Press(r.Context(), domain.SessionID(sessioncaller.From(r.Context())), session, press)
}
