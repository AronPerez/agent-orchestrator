package controllers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
)

type fakeManagerChanges struct {
	worker, manager domain.SessionID
	calls           int
	changed         domain.ManagerChanged
	err             error
}

func (f *fakeManagerChanges) Change(_ context.Context, worker, manager domain.SessionID) (domain.ManagerChanged, error) {
	f.calls++
	f.worker, f.manager = worker, manager
	return f.changed, f.err
}

func putManager(t *testing.T, svc controllers.SessionManagerService, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := chi.NewRouter()
	(&controllers.SessionManagerController{Svc: svc}).Register(r)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPut, "/sessions/web-1/manager", strings.NewReader(body)))
	return w
}

func TestChangeManagerAnswersWithTheStoredValues(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		changed    domain.ManagerChanged
		want       string
	}{
		{"a manager", `{"managerSessionId":"web-2"}`, domain.ManagerChanged{Manager: "web-2"}, `{"managerSessionId":"web-2","previousManagerSessionId":null}`},
		{"as started", `{"managerSessionId":null}`, domain.ManagerChanged{Previous: "web-2"}, `{"managerSessionId":null,"previousManagerSessionId":"web-2"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &fakeManagerChanges{changed: tc.changed}
			w := putManager(t, svc, tc.body)
			if got := strings.TrimSpace(w.Body.String()); w.Code != http.StatusOK || got != tc.want {
				t.Fatalf("PUT = %d %s, want %s", w.Code, got, tc.want)
			}
			if svc.worker != "web-1" || svc.manager != tc.changed.Manager {
				t.Fatalf("asked for %q under %q", svc.worker, svc.manager)
			}
		})
	}
}

func TestChangeManagerNeedsTheManagerNamed(t *testing.T) {
	for body, code := range map[string]string{
		`{}`:                                  "MANAGER_REQUIRED",
		`{"managerSessionId":""}`:             "MANAGER_REQUIRED",
		`{"managerSessionId":" "}`:            "MANAGER_REQUIRED",
		`{"managerSessionId":7}`:              "INVALID_JSON",
		`{"manager":"web-2"}`:                 "INVALID_JSON",
		`{"managerSessionId":"web-2"`:         "INVALID_JSON",
		`{"managerSessionId":null,"x":false}`: "INVALID_JSON",
	} {
		svc := &fakeManagerChanges{}
		w := putManager(t, svc, body)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), code) || svc.calls != 0 {
			t.Errorf("PUT %s = %d %s after %d changes, want %s and none", body, w.Code, w.Body, svc.calls, code)
		}
	}
}

func TestChangeManagerPassesARefusalOn(t *testing.T) {
	w := putManager(t, &fakeManagerChanges{err: apierr.Conflict("MANAGER_CLOSED", "Session web-2 is closed. Name an open manager.", nil)}, `{"managerSessionId":"web-2"}`)
	var body struct{ Code, Message string }
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusConflict || body.Code != "MANAGER_CLOSED" || body.Message != "Session web-2 is closed. Name an open manager." {
		t.Fatalf("PUT = %d %+v", w.Code, body)
	}
}

func TestSessionsNameAManagerOnlyWhenItWasChanged(t *testing.T) {
	svc := newFakeSessionService()
	started := svc.sessions["ao-1"]
	started.ParentSessionID = "ao-9"
	svc.sessions["ao-1"] = started
	changed := started
	changed.ID, changed.ManagerSessionID = "ao-2", "ao-3"
	svc.sessions["ao-2"] = changed
	srv := newSessionTestServer(t, svc)

	type view struct {
		ID               string  `json:"id"`
		ParentSessionID  string  `json:"parentSessionId"`
		ManagerSessionID *string `json:"managerSessionId"`
	}
	check := func(where string, got view) {
		t.Helper()
		if got.ParentSessionID != "ao-9" {
			t.Errorf("%s: %s was started by %q, want ao-9", where, got.ID, got.ParentSessionID)
		}
		switch {
		case got.ID == "ao-1" && got.ManagerSessionID != nil:
			t.Errorf("%s: the unchanged session names the manager %q", where, *got.ManagerSessionID)
		case got.ID == "ao-2" && (got.ManagerSessionID == nil || *got.ManagerSessionID != "ao-3"):
			t.Errorf("%s: the changed session does not name ao-3", where)
		}
	}
	body, status, _ := doRequest(t, srv, http.MethodGet, "/api/v1/sessions", "")
	var list struct{ Sessions []view }
	if err := json.Unmarshal(body, &list); err != nil || status != http.StatusOK || len(list.Sessions) != 2 {
		t.Fatalf("list = %d %s (%v)", status, body, err)
	}
	for _, got := range list.Sessions {
		check("list", got)
	}
	for _, id := range []string{"ao-1", "ao-2"} {
		body, status, _ := doRequest(t, srv, http.MethodGet, "/api/v1/sessions/"+id, "")
		var one struct{ Session view }
		if err := json.Unmarshal(body, &one); err != nil || status != http.StatusOK || one.Session.ID != id {
			t.Fatalf("get %s = %d %s (%v)", id, status, body, err)
		}
		check("single", one.Session)
	}
}
