package controllers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
)

type fakeRequestFinder struct{ *fakeSessionService }

func (fakeRequestFinder) FindByClientRequest(_ context.Context, id string) (domain.Session, sessionsvc.ClientRequestState, error) {
	if id != "sent/1" {
		return domain.Session{}, sessionsvc.ClientRequestNone, nil
	}
	return domain.Session{SessionRecord: domain.SessionRecord{ID: "ao-1", ProjectID: "ao", ClientRequestID: id}}, sessionsvc.ClientRequestStarted, nil
}

// The app reads a 404 as a daemon too old to be asked, so an unknown request must answer 200.
func TestSessionRequestAPI(t *testing.T) {
	r := chi.NewRouter()
	r.Route("/api/v1", func(r chi.Router) {
		(&controllers.SessionsController{Svc: fakeRequestFinder{newFakeSessionService()}}).Register(r)
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	for _, tc := range []struct {
		query, body string
		status      int
	}{
		{"?clientRequestId=sent%2F1", `"id":"ao-1"`, http.StatusOK},
		{"?clientRequestId=never", `{"state":"none"}`, http.StatusOK},
		{"", `INVALID_CLIENT_REQUEST_ID`, http.StatusBadRequest},
	} {
		body, status, _ := doRequest(t, srv, http.MethodGet, "/api/v1/session-requests"+tc.query, "")
		if status != tc.status || !strings.Contains(string(body), tc.body) {
			t.Fatalf("%q: status %d body %s", tc.query, status, body)
		}
	}
}
