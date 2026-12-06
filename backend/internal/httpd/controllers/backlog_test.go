package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	backlogsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/backlog"
)

type fakeBacklogService struct {
	enqueue backlogsvc.EnqueueInput
	filter  domain.BacklogFilter
	tasks   []domain.BacklogTask
	remove  error
	bump    error
}

func (f *fakeBacklogService) Enqueue(_ context.Context, input backlogsvc.EnqueueInput) (domain.BacklogTask, int, error) {
	f.enqueue = input
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	return domain.BacklogTask{ID: "task-ab12", ProjectID: input.ProjectID, Name: input.Name, Prompt: input.Prompt, Priority: input.Priority, Status: domain.BacklogQueued, CreatedBy: input.CreatedBy, CreatedAt: now, UpdatedAt: now}, 3, nil
}
func (f *fakeBacklogService) List(_ context.Context, filter domain.BacklogFilter) ([]domain.BacklogTask, error) {
	f.filter = filter
	return f.tasks, nil
}
func (f *fakeBacklogService) Remove(context.Context, domain.BacklogTaskID) error { return f.remove }
func (f *fakeBacklogService) Bump(_ context.Context, id domain.BacklogTaskID, priority *domain.BacklogPriority) (domain.BacklogTask, int, error) {
	if f.bump != nil {
		return domain.BacklogTask{}, 0, f.bump
	}
	p := domain.BacklogNormal
	if priority != nil {
		p = *priority
	}
	return domain.BacklogTask{ID: id, ProjectID: "demo", Priority: p, Status: domain.BacklogQueued}, 1, nil
}
func (f *fakeBacklogService) Slots(context.Context, domain.ProjectID) (int, int, error) {
	return 2, 3, nil
}

func backlogTestRouter(service BacklogService) http.Handler {
	r := chi.NewRouter()
	r.Use(caller.Middleware)
	(&BacklogController{Svc: service}).Register(r)
	return r
}

func TestBacklogEnqueueReturnsPosition(t *testing.T) {
	service := &fakeBacklogService{}
	req := httptest.NewRequest(http.MethodPost, "/projects/demo/backlog", strings.NewReader(`{"name":"Fix","prompt":"repair it","priority":"high","expiresInSeconds":3600}`))
	req.Header.Set(caller.Header, "worker-1")
	rec := httptest.NewRecorder()
	backlogTestRouter(service).ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var response BacklogTaskEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Task.ID != "task-ab12" || response.Position != 3 || response.Slots == nil || response.Slots.Used != 2 || response.Slots.Limit != 3 {
		t.Fatalf("response=%+v", response)
	}
	if service.enqueue.CreatedBy != "worker-1" || service.enqueue.Priority != domain.BacklogHigh || service.enqueue.ExpiresIn != time.Hour {
		t.Fatalf("input=%+v", service.enqueue)
	}
}

func TestBacklogEnqueueRejectsNegativeExpiry(t *testing.T) {
	service := &fakeBacklogService{}
	rec := httptest.NewRecorder()
	backlogTestRouter(service).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/projects/demo/backlog", strings.NewReader(`{"prompt":"repair it","expiresInSeconds":-1}`)))
	if rec.Code != http.StatusBadRequest || service.enqueue.Prompt != "" {
		t.Fatalf("status=%d body=%s input=%+v", rec.Code, rec.Body.String(), service.enqueue)
	}
}

func TestBacklogRemoveRunningIs409(t *testing.T) {
	service := &fakeBacklogService{remove: apierr.Conflict("BACKLOG_TASK_NOT_QUEUED", "already running", nil)}
	rec := httptest.NewRecorder()
	backlogTestRouter(service).ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/backlog/task-1", nil))
	if rec.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestBacklogBumpUnknownIs404(t *testing.T) {
	service := &fakeBacklogService{bump: apierr.NotFound("BACKLOG_TASK_NOT_FOUND", "missing")}
	rec := httptest.NewRecorder()
	backlogTestRouter(service).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/backlog/missing/bump", strings.NewReader(`{}`)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestBacklogListFiltersByProject(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	service := &fakeBacklogService{tasks: []domain.BacklogTask{{ID: "task-1", ProjectID: "demo", Priority: domain.BacklogNormal, Status: domain.BacklogFinished, CreatedAt: now, UpdatedAt: now}}}
	rec := httptest.NewRecorder()
	backlogTestRouter(service).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/backlog?project=demo&status=finished", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if service.filter.ProjectID == nil || *service.filter.ProjectID != "demo" || service.filter.Status == nil || *service.filter.Status != domain.BacklogFinished || !service.filter.IncludeHistory {
		t.Fatalf("filter=%+v", service.filter)
	}
	var response ListBacklogTasksResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || len(response.Tasks) != 1 || len(response.Projects) != 1 || response.Projects[0].Slots.Used != 2 {
		t.Fatalf("response=%+v err=%v", response, err)
	}
}
