package controllers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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
	hold         *domain.BacklogHold
	ticketsFor   domain.ProjectID
	ticketFilter backlogsvc.TicketFilter
	tickets      backlogsvc.TicketList
	enqueue      backlogsvc.EnqueueInput
	filter       domain.BacklogFilter
	tasks        []domain.BacklogTask
	remove       error
	bump         error
	slotsErr     error
}

func (f *fakeBacklogService) Enqueue(_ context.Context, input backlogsvc.EnqueueInput) (domain.BacklogTask, int, error) {
	f.enqueue = input
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	return domain.BacklogTask{ID: "task-ab12", ProjectID: input.ProjectID, Name: input.Name, Prompt: input.Prompt, Priority: input.Priority, Status: domain.BacklogQueued, CreatedBy: input.CreatedBy, OriginTurnID: input.OriginTurnID, CreatedAt: now, UpdatedAt: now}, 3, nil
}
func (f *fakeBacklogService) List(_ context.Context, filter domain.BacklogFilter) ([]domain.BacklogTask, error) {
	f.filter = filter
	start := min(int(filter.Offset), len(f.tasks))
	return f.tasks[start:min(start+int(filter.Limit), len(f.tasks))], nil
}
func (f *fakeBacklogService) QueuePosition(_ context.Context, task domain.BacklogTask) (int, error) {
	return int(task.QueueSeq), nil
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
func (f *fakeBacklogService) Tickets(_ context.Context, project domain.ProjectID, filter backlogsvc.TicketFilter) (backlogsvc.TicketList, error) {
	f.ticketsFor, f.ticketFilter = project, filter
	return f.tickets, nil
}

func (f *fakeBacklogService) Hold(context.Context, domain.ProjectID) (*domain.BacklogHold, error) {
	return f.hold, nil
}

func (f *fakeBacklogService) Slots(context.Context, domain.ProjectID) (int, int, error) {
	return 2, 3, f.slotsErr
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

func TestBacklogEnqueueKeepsTaskWhenSlotsReadFails(t *testing.T) {
	service := &fakeBacklogService{slotsErr: errors.New("capacity unavailable")}
	rec := httptest.NewRecorder()
	backlogTestRouter(service).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/projects/demo/backlog", strings.NewReader(`{"prompt":"repair it"}`)))
	var response BacklogTaskEnvelope
	if err := json.Unmarshal(rec.Body.Bytes(), &response); rec.Code != http.StatusCreated || err != nil || response.Task.ID != "task-ab12" || response.Slots != nil {
		t.Fatalf("status=%d response=%+v body=%s", rec.Code, response, rec.Body.String())
	}
}

func TestBacklogListPagesPastFiveHundred(t *testing.T) {
	service := &fakeBacklogService{}
	for i := 1; i <= 501; i++ {
		service.tasks = append(service.tasks, domain.BacklogTask{
			ID: domain.BacklogTaskID(fmt.Sprintf("task-%d", i)), ProjectID: "demo", Status: domain.BacklogQueued, QueueSeq: int64(i),
		})
	}
	router := backlogTestRouter(service)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/backlog?project=demo", nil))
	var first ListBacklogTasksResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &first); rec.Code != http.StatusOK || err != nil || len(first.Tasks) != 500 || first.NextOffset == nil || *first.NextOffset != 500 {
		t.Fatalf("first page: status=%d tasks=%d next=%v err=%v", rec.Code, len(first.Tasks), first.NextOffset, err)
	}
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/backlog?project=demo&offset=500", nil))
	var second ListBacklogTasksResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &second); rec.Code != http.StatusOK || err != nil || len(second.Tasks) != 1 || second.Tasks[0].ID != "task-501" || second.Tasks[0].Position != 501 || second.NextOffset != nil {
		t.Fatalf("second page: status=%d body=%s err=%v", rec.Code, rec.Body.String(), err)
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

func TestBacklogListSaysWhyAProjectIsHeld(t *testing.T) {
	resets := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	service := &fakeBacklogService{hold: &domain.BacklogHold{
		Reason: domain.BacklogHoldAccount, Message: "used its limit", Harness: domain.HarnessClaudeCode, ResetsAt: &resets,
	}}
	rec := httptest.NewRecorder()
	backlogTestRouter(service).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/backlog?project=demo", nil))
	var response ListBacklogTasksResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || len(response.Projects) != 1 {
		t.Fatalf("response=%s err=%v", rec.Body.String(), err)
	}
	hold := response.Projects[0].Hold
	if hold == nil || hold.Reason != "account_limit" || hold.Message != "used its limit" || hold.Harness != "claude-code" || hold.ResetsAt == nil || !hold.ResetsAt.Equal(resets) {
		t.Fatalf("hold=%+v", hold)
	}

	service.hold = nil
	rec = httptest.NewRecorder()
	backlogTestRouter(service).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/backlog?project=demo", nil))
	if strings.Contains(rec.Body.String(), "hold") {
		t.Fatalf("an unheld project says nothing: %s", rec.Body.String())
	}
}

func TestProjectTicketsPassesTheFilterAndNeverSendsNullLists(t *testing.T) {
	service := &fakeBacklogService{tickets: backlogsvc.TicketList{
		Provider: domain.TrackerProviderGitHub, Repo: "acme/demo",
		Tickets: []backlogsvc.Ticket{{ID: "github:acme/demo#7", Ref: "#7", Title: "Fix it"}},
	}}
	rec := httptest.NewRecorder()
	backlogTestRouter(service).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/projects/demo/tickets?q=fix&assignee=alice&label=bug", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if service.ticketsFor != "demo" || service.ticketFilter != (backlogsvc.TicketFilter{Query: "fix", Assignee: "alice", Label: "bug"}) {
		t.Fatalf("project=%s filter=%+v", service.ticketsFor, service.ticketFilter)
	}
	if body := rec.Body.String(); !strings.Contains(body, `"labels":[]`) || !strings.Contains(body, `"assignees":[]`) || !strings.Contains(body, `"repo":"acme/demo"`) {
		t.Fatalf("body=%s", body)
	}
}

type fakeCallerTurns map[domain.SessionID]string

func (f fakeCallerTurns) CallerTurnID(_ context.Context, session domain.SessionID) string {
	return f[session]
}

func (fakeCallerTurns) TeamRequestTurnID(context.Context, domain.SessionID) string { return "" }

func TestBacklogEnqueueKeepsTheCallersTurn(t *testing.T) {
	for from, want := range map[string]string{"orch-1": "turn-1", "worker-1": "", "": ""} {
		service := &fakeBacklogService{}
		r := chi.NewRouter()
		r.Use(caller.Middleware)
		(&BacklogController{Svc: service, Turns: fakeCallerTurns{"orch-1": "turn-1"}}).Register(r)
		req := httptest.NewRequest(http.MethodPost, "/projects/demo/backlog", strings.NewReader(`{"prompt":"repair it"}`))
		req.Header.Set(caller.Header, from)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		var response BacklogTaskEnvelope
		if err := json.Unmarshal(rec.Body.Bytes(), &response); rec.Code != http.StatusCreated || err != nil {
			t.Fatalf("status=%d body=%s err=%v", rec.Code, rec.Body.String(), err)
		}
		if service.enqueue.OriginTurnID != want || response.Task.OriginTurnID != want {
			t.Fatalf("caller %q: stored %q, returned %q, want %q", from, service.enqueue.OriginTurnID, response.Task.OriginTurnID, want)
		}
	}
}

func TestBacklogListFiltersByOriginTurn(t *testing.T) {
	service := &fakeBacklogService{tasks: []domain.BacklogTask{{ID: "task-1", ProjectID: "demo", Status: domain.BacklogQueued, QueueSeq: 7, OriginTurnID: "turn-2"}}}
	rec := httptest.NewRecorder()
	backlogTestRouter(service).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/backlog?originTurnId=turn-1&originTurnId=turn-2", nil))
	var response ListBacklogTasksResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); rec.Code != http.StatusOK || err != nil || len(response.Tasks) != 1 {
		t.Fatalf("status=%d body=%s err=%v", rec.Code, rec.Body.String(), err)
	}
	if !slices.Equal(service.filter.OriginTurnIDs, []string{"turn-1", "turn-2"}) || !service.filter.IncludeHistory {
		t.Fatalf("filter=%+v", service.filter)
	}
	if got := response.Tasks[0]; got.OriginTurnID != "turn-2" || got.Position != 7 {
		t.Fatalf("task=%+v, want its turn and its place in the whole queue", got)
	}
}
