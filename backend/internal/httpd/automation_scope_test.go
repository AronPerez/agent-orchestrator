package httpd

import (
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
)

// The desktop manages a remote host's automations with the credential it saved
// for that host, which is a full one. These tests pin that boundary: a full
// credential reaches every automation route over the LAN, and the two scoped
// capability tokens (agent coordination, decision sync) reach none of them, so
// an agent on one machine cannot plant a recurring job on another.

type automationRoute struct{ method, path string }

// automationScopeRoutes is every route AutomationsController.Register mounts, with
// ids filled in. TestAutomationRouteTableMatchesTheController keeps it complete.
var automationScopeRoutes = []automationRoute{
	{http.MethodGet, "/api/v1/automations"},
	{http.MethodPost, "/api/v1/automations"},
	{http.MethodPost, "/api/v1/automations/schedule-preview"},
	{http.MethodGet, "/api/v1/automations/automation-1"},
	{http.MethodPatch, "/api/v1/automations/automation-1"},
	{http.MethodDelete, "/api/v1/automations/automation-1"},
	{http.MethodGet, "/api/v1/automations/automation-1/runs"},
	{http.MethodPost, "/api/v1/automations/automation-1/run"},
}

// newAutomationHost is a pairing host whose router serves the real automation
// controller with no service, so a request that clears the LAN filters reaches
// the handler and answers 501 NOT_IMPLEMENTED rather than 403 or 404.
func newAutomationHost(t *testing.T) *pairingHost {
	t.Helper()
	h := newPairingHost(t)
	// /api/v1 is already mounted on the host's router, so mirror each route of
	// the real controller onto it and let a private router dispatch.
	controller := automationControllerRouter()
	if err := chi.Walk(controller, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		h.router.MethodFunc(method, route, controller.ServeHTTP)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return h
}

func automationControllerRouter() chi.Router {
	r := chi.NewRouter()
	r.Route("/api/v1", func(r chi.Router) { (&controllers.AutomationsController{}).Register(r) })
	return r
}

func reachedAutomationHandler(status int, body map[string]any) bool {
	return status == http.StatusNotImplemented && body["code"] == "NOT_IMPLEMENTED"
}

func TestFullCredentialsReachEveryAutomationRouteOverTheLAN(t *testing.T) {
	h := newAutomationHost(t)
	_, deviceToken := h.pair("secret12", "Desktop")
	for name, bearer := range map[string]string{"connection password": "secret12", "full device token": deviceToken} {
		for _, route := range automationScopeRoutes {
			if status, body := h.remote(route.method, route.path, bearer, map[string]string{}); !reachedAutomationHandler(status, body) {
				t.Errorf("%s: %s %s did not reach the handler: status=%d body=%v", name, route.method, route.path, status, body)
			}
		}
	}
}

func TestScopedTokensCannotReachAnyAutomationRoute(t *testing.T) {
	h := newAutomationHost(t)
	_, coordination := h.remote(http.MethodPost, "/api/v1/remote-host/coordination-token", "secret12", map[string]string{"clientId": "h_agent"})
	_, sync := h.mustIssueDecisionSync("secret12", "h_laptop")
	tokens := map[string]string{"agent-coordination": coordination["token"].(string), "decision-sync": sync}
	for name, bearer := range tokens {
		if bearer == "" {
			t.Fatalf("%s: no token was issued", name)
		}
		for _, route := range automationScopeRoutes {
			if status, body := h.remote(route.method, route.path, bearer, map[string]string{}); status != http.StatusForbidden || body["code"] != "CREDENTIAL_SCOPE_DENIED" {
				t.Errorf("%s token: %s %s: status=%d body=%v, want 403 CREDENTIAL_SCOPE_DENIED", name, route.method, route.path, status, body)
			}
		}
	}
}

func TestAutomationRoutesAreNotLANControlBlocked(t *testing.T) {
	for _, route := range automationScopeRoutes {
		if isLANControlBlockedPath(route.path) || isLANControlBlockedRequest(route.method, route.path) {
			t.Errorf("%s %s is blocked on the LAN listener; the desktop could not manage a remote host's automations", route.method, route.path)
		}
	}
}

// A new automation route must be decided on purpose: add it to automationScopeRoutes
// so the two tests above cover it.
func TestAutomationRouteTableMatchesTheController(t *testing.T) {
	registered := map[string]bool{}
	if err := chi.Walk(automationControllerRouter(), func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		registered[method+" "+route] = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// chi names the id segment {automationId}; the table holds a concrete id.
	listed := map[string]bool{}
	for _, route := range automationScopeRoutes {
		listed[route.method+" "+strings.Replace(route.path, "automation-1", "{automationId}", 1)] = true
	}
	for key := range registered {
		if !listed[key] {
			t.Errorf("route %s is registered by AutomationsController but missing from automationScopeRoutes", key)
		}
	}
	for key := range listed {
		if !registered[key] {
			t.Errorf("automationScopeRoutes lists %s, which AutomationsController no longer registers", key)
		}
	}
}
