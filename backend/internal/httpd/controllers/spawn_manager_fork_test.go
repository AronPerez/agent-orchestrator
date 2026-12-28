package controllers_test

import (
	"net/http"
	"strings"
	"testing"
)

func TestEveryStartCallTakesAManager(t *testing.T) {
	svc := newFakeSessionService()
	srv := newSessionTestServer(t, svc)
	if body, status, _ := doRequest(t, srv, http.MethodPost, "/api/v1/sessions",
		`{"projectId":"ao","kind":"worker","harness":"codex","prompt":"fix","parentSessionId":"ao-1","managerSessionId":" ao-3 "}`); status != http.StatusCreated ||
		svc.lastSpawn.ManagerSessionID != "ao-3" || svc.lastSpawn.ParentSessionID != "ao-1" {
		t.Errorf("session call = %d %s, started with manager %q, starter %q", status, body, svc.lastSpawn.ManagerSessionID, svc.lastSpawn.ParentSessionID)
	}
	if body, status, _ := doRequest(t, srv, http.MethodPost, "/api/v1/orchestrators/delegate",
		`{"projectId":"ao","brief":"fix","managerSessionId":" ao-3 "}`); status != http.StatusAccepted || svc.delegationInput.ManagerSessionID != "ao-3" {
		t.Errorf("new task = %d %s, started with manager %q", status, body, svc.delegationInput.ManagerSessionID)
	}
	if body, status, _ := doRequest(t, srv, http.MethodPut, "/api/v1/task-preparations/prep-token/agent",
		`{"managerSessionId":" ao-3 "}`); status != http.StatusNoContent || svc.taskAgentInput.ManagerSessionID != "ao-3" {
		t.Errorf("early start = %d %s, manager %q", status, body, svc.taskAgentInput.ManagerSessionID)
	}
}

func TestTheServiceSaysThatAStartTakesAManager(t *testing.T) {
	srv := newSessionTestServer(t, newFakeSessionService())
	if body, status, _ := doRequest(t, srv, http.MethodGet, "/api/v1/coordination/capabilities", ""); status != http.StatusOK || !strings.Contains(string(body), `"spawn-manager"`) {
		t.Errorf("capabilities = %d %s", status, body)
	}
}

func TestASpaceInTheManagerIsNotAnotherRequest(t *testing.T) {
	svc := newFakeSessionService()
	srv := newSessionTestServer(t, svc)
	hashes := map[string][]string{}
	for _, manager := range []string{"ao-3", " ao-3 ", "ao-4"} {
		doRequest(t, srv, http.MethodPost, "/api/v1/sessions", `{"clientRequestId":"r1","projectId":"ao","kind":"worker","harness":"codex","prompt":"fix","managerSessionId":"`+manager+`"}`)
		doRequest(t, srv, http.MethodPost, "/api/v1/orchestrators/delegate", `{"clientRequestId":"r1","projectId":"ao","brief":"fix","managerSessionId":"`+manager+`"}`)
		hashes["session"] = append(hashes["session"], svc.lastSpawn.ClientRequestHash)
		hashes["new task"] = append(hashes["new task"], svc.delegationInput.ClientRequestHash)
	}
	for route, got := range hashes {
		if got[0] == "" || got[0] != got[1] || got[0] == got[2] {
			t.Errorf("%s: same manager %q and %q, another %q", route, got[0], got[1], got[2])
		}
	}
}
