package httpd

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
)

func TestATokenReadsOnlyItsProjectsSwarms(t *testing.T) {
	registry, err := access.LoadRegistry(access.TokensPath(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	grant, err := access.NewGrant(access.LevelRead, []string{"api"}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	_, secret, err := registry.Create("api reader", grant, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouterWithControl(config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, APIDeps{Access: registry}, ControlDeps{})

	for query, refused := range map[string]bool{"?projectId=api": false, "?projectId=web": true, "": true, "?sessionId=web-1": true,
		"/swarm-1?projectId=api": false, "/swarm-1?projectId=web": true, "/swarm-1": true} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/swarms"+query, nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if got := strings.Contains(w.Body.String(), "GRANT_REFUSED"); got != refused {
			t.Errorf("%q: %d %s, refused want %v", query, w.Code, w.Body.String(), refused)
		}
	}
}
