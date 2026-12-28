package controllers_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestSessionsAPI_SaysWhoGetsTheReports(t *testing.T) {
	for want, to := range map[string]*domain.SessionReportsTo{
		`"reportsTo":{"sessionId":"ao-2"}`: {SessionID: "ao-2"},
		`"reportsTo":{}`:                   {},
		"":                                 nil,
	} {
		svc := newFakeSessionService()
		session := svc.sessions["ao-1"]
		session.ReportsTo = to
		svc.sessions["ao-1"] = session
		srv := newSessionTestServer(t, svc)
		for _, path := range []string{"/api/v1/sessions/ao-1", "/api/v1/sessions"} {
			body, status, _ := doRequest(t, srv, http.MethodGet, path, "")
			if status != http.StatusOK || !strings.Contains(string(body), want) || strings.Contains(string(body), "reportsTo") != (to != nil) {
				t.Errorf("GET %s: status = %d, body = %s, want %q", path, status, body, want)
			}
		}
	}
}
