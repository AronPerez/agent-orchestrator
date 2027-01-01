package controllers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/orchestratorevent"
)

type recordingFollowUps struct {
	created []orchestratorevent.CreateFollowUpInput
	set     orchestratorevent.ProjectFollowUpInput
	edit    orchestratorevent.FollowUpEdit
	withOwn int
}

func (s *recordingFollowUps) Create(_ context.Context, in orchestratorevent.CreateFollowUpInput) (domain.OrchestratorFollowUp, error) {
	s.created = append(s.created, in)
	return domain.OrchestratorFollowUp{ID: "fu_1"}, nil
}

func (s *recordingFollowUps) List(context.Context, domain.SessionID, bool) ([]domain.OrchestratorFollowUp, error) {
	return nil, nil
}

func (s *recordingFollowUps) Cancel(context.Context, domain.SessionID, string) (domain.OrchestratorFollowUp, error) {
	return domain.OrchestratorFollowUp{}, nil
}

func (s *recordingFollowUps) ListProject(context.Context, domain.ProjectID) ([]domain.OrchestratorFollowUp, error) {
	return nil, nil
}

func (s *recordingFollowUps) CancelProject(context.Context, domain.ProjectID, string) (domain.OrchestratorFollowUp, error) {
	return domain.OrchestratorFollowUp{}, nil
}

func (s *recordingFollowUps) ListProjectWithOwn(context.Context, domain.ProjectID) ([]domain.OrchestratorFollowUp, error) {
	s.withOwn++
	return []domain.OrchestratorFollowUp{{ID: "fu_own", RequestedBy: domain.FollowUpRequestedByOrchestrator}}, nil
}

func (s *recordingFollowUps) CreateProject(_ context.Context, _ domain.ProjectID, in orchestratorevent.ProjectFollowUpInput) (domain.OrchestratorFollowUp, error) {
	s.set = in
	return domain.OrchestratorFollowUp{ID: "fu_1"}, nil
}

func (s *recordingFollowUps) EditProject(_ context.Context, _ domain.ProjectID, _ string, edit orchestratorevent.FollowUpEdit) (domain.OrchestratorFollowUp, error) {
	s.edit = edit
	return domain.OrchestratorFollowUp{ID: "fu_1"}, nil
}

func TestTheAppManagesAProjectsFollowUps(t *testing.T) {
	svc := &recordingFollowUps{}
	r := chi.NewRouter()
	(&controllers.FollowUpsController{Svc: svc}).Register(r)
	call := func(method, path, body string, want int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
		if rec.Code != want {
			t.Fatalf("%s %s %s = %d %s, want %d", method, path, body, rec.Code, rec.Body.String(), want)
		}
		return rec.Body.String()
	}
	if got := call(http.MethodGet, "/projects/p/follow-ups", "", 200); strings.Contains(got, "fu_own") || svc.withOwn != 0 {
		t.Fatalf("an app that does not ask is sent the orchestrator's own: %s", got)
	}
	if got := call(http.MethodGet, "/projects/p/follow-ups?own=true", "", 200); !strings.Contains(got, `"requestedBy":"orchestrator"`) {
		t.Fatalf("own = %s", got)
	}
	at := time.Date(2027, 1, 2, 15, 0, 0, 0, time.UTC)
	call(http.MethodPost, "/projects/p/follow-ups", `{"instruction":"call","dueAt":"2027-01-02T09:00:00-06:00"}`, 201)
	if !svc.set.At.Equal(at) || svc.set.Instruction != "call" {
		t.Fatalf("set = %+v", svc.set)
	}
	call(http.MethodPatch, "/projects/p/follow-ups/fu_1", `{"dueAt":"2027-01-02T15:00:00Z"}`, 200)
	if svc.edit.Instruction != nil || svc.edit.Event != nil || svc.edit.At == nil || !svc.edit.At.Equal(at) {
		t.Fatalf("edit = %+v, want only the time", svc.edit)
	}
	call(http.MethodPatch, "/projects/p/follow-ups/fu_1", `{"requestedBy":"user"}`, 400)
}

func TestCreateFollowUpRefusesSecondsThatOverflowADuration(t *testing.T) {
	svc := &recordingFollowUps{}
	r := chi.NewRouter()
	(&controllers.FollowUpsController{Svc: svc}).Register(r)
	for _, body := range []string{
		`{"delaySeconds":18446744074,"instruction":"check"}`,
		`{"delaySeconds":2592001,"instruction":"check"}`,
		`{"workerId":"w","state":"done","timeoutSeconds":18446744074,"instruction":"check"}`,
		`{"delaySeconds":-1,"instruction":"check"}`,
	} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/sessions/orch/follow-ups", strings.NewReader(body)))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", body, rec.Code)
		}
	}
	if len(svc.created) != 0 {
		t.Fatalf("service was called with %+v", svc.created)
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/sessions/orch/follow-ups", strings.NewReader(`{"delaySeconds":2592000,"instruction":"check"}`)))
	if rec.Code != http.StatusCreated || len(svc.created) != 1 {
		t.Fatalf("30 days: status %d, calls %d", rec.Code, len(svc.created))
	}
}
