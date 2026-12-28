package httpd

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
)

// Before it names a manager, a caller asks whether the service knows the field.
// Every token may ask; only its grant lets it start the worker.
func TestATokenNamesAManagerOnlyWhereItMayStartSessions(t *testing.T) {
	const list, spawn = "/api/v1/coordination/capabilities", `{"projectId":"api","prompt":"hi","managerSessionId":"api-1"}`
	f := newGateFixture(t)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		f.router.Method(method, list, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	}
	f.router.Put("/api/v1/sessions/{sessionId}/manager", func(http.ResponseWriter, *http.Request) {})
	read, operate := f.token("reader", access.LevelRead, "api"), f.token("starter", access.LevelOperate, "api")
	elsewhere, manage := f.token("other", access.LevelOperate, "web"), f.token("admin", access.LevelManage)
	for name, tc := range map[string]struct {
		call   gateCall
		status int
		reason string
	}{
		"reader reads the list":       {gateCall{method: http.MethodGet, path: list, token: read}, 200, ""},
		"starter reads the list":      {gateCall{method: http.MethodGet, path: list, token: operate}, 200, ""},
		"only reading it is open":     {gateCall{method: http.MethodPost, path: list, token: manage}, 403, access.ReasonCatalog},
		"starter names a manager":     {gateCall{method: http.MethodPost, path: "/api/v1/sessions", body: spawn, token: operate}, 200, ""},
		"reader starts nothing":       {gateCall{method: http.MethodPost, path: "/api/v1/sessions", body: spawn, token: read}, 403, access.ReasonLevel},
		"nor does one for another":    {gateCall{method: http.MethodPost, path: "/api/v1/sessions", body: spawn, token: elsewhere}, 403, access.ReasonProject},
		"no token changes it later":   {gateCall{method: http.MethodPut, path: "/api/v1/sessions/api-1/manager", token: manage}, 403, access.ReasonCatalog},
		"an unknown token reads none": {gateCall{method: http.MethodGet, path: list, token: access.TokenPrefix + "ff"}, 401, ""},
	} {
		if status, _, reason := f.do(tc.call); status != tc.status || reason != tc.reason {
			t.Errorf("%s: got %d %q, want %d %q", name, status, reason, tc.status, tc.reason)
		}
	}

	router := NewRouterWithControl(config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, APIDeps{Access: f.registry}, ControlDeps{})
	req := httptest.NewRequest(http.MethodGet, list, http.NoBody)
	req.Header.Set("Authorization", "Bearer "+read)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"spawn-manager"`) {
		t.Errorf("the real route with a token: %d %s", w.Code, w.Body)
	}
}
