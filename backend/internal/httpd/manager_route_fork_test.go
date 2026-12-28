package httpd

import (
	"net/http"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestTheManagerRouteIsForPeople(t *testing.T) {
	const path, body = "/api/v1/sessions/ao-2/manager", `{"managerSessionId":"ao-3"}`
	for _, mode := range []domain.OrchestratorMode{domain.OrchestratorModeV1, domain.OrchestratorModeV2} {
		if rec := guardedCall(t, guardedRouter(mode, false), http.MethodPut, path, "ao-1", body); rec.Code != http.StatusForbidden {
			t.Errorf("%s: an agent's call = %d %s, want 403", mode, rec.Code, rec.Body)
		}
	}
	r := NewRouterWithControl(config.Config{}, nil, nil, APIDeps{}, ControlDeps{})
	if rec := guardedCall(t, r, http.MethodPut, path, "ao-1", body); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "not available to agents") {
		t.Errorf("an agent's call to the served route = %d %s, want 403", rec.Code, rec.Body)
	}
	if rec := guardedCall(t, r, http.MethodPut, path, "", body); rec.Code != http.StatusNotImplemented {
		t.Errorf("a person's call to the served route = %d %s, want it to reach the route", rec.Code, rec.Body)
	}
}
