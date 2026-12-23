package controllers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	backlogsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/backlog"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

// End to end through the real queue, store and route: the same queue command
// sent again, also many times at once, leaves one task.
func TestBacklogEnqueueWithARequestIDStoresOneTask(t *testing.T) {
	ctx := context.Background()
	store := sqlitetest.MustOpen(t)
	for _, id := range []string{"shop", "site"} {
		if err := store.UpsertProject(ctx, domain.ProjectRecord{ID: id, Path: t.TempDir(), RegisteredAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	router := chi.NewRouter()
	(&controllers.BacklogController{Svc: backlogsvc.New(backlogsvc.Deps{Store: store})}).Register(router)
	post := func(project, prompt string) (int, string, string) {
		body := `{"clientRequestId":"r1","name":"worker","prompt":"` + prompt + `"}`
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/projects/"+project+"/backlog", strings.NewReader(body)))
		var response controllers.BacklogTaskEnvelope
		_ = json.Unmarshal(rec.Body.Bytes(), &response)
		return rec.Code, response.Task.ID, rec.Body.String()
	}

	var wait sync.WaitGroup
	ids := make([]string, 8)
	for i := range ids {
		wait.Go(func() {
			code, id, body := post("shop", "fix it")
			if code != http.StatusCreated {
				t.Errorf("status=%d body=%s", code, body)
			}
			ids[i] = id
		})
	}
	wait.Wait()
	for _, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatalf("task ids = %v, want the same one for every request", ids)
		}
	}

	if code, _, body := post("shop", "other work"); code != http.StatusConflict || !strings.Contains(body, "BACKLOG_REQUEST_CONFLICT") {
		t.Fatalf("same id with other work: status=%d body=%s", code, body)
	}
	if code, id, body := post("site", "fix it"); code != http.StatusCreated || id == ids[0] {
		t.Fatalf("same id in another project: status=%d body=%s, want its own task", code, body)
	}
	tasks, err := store.ListBacklogTasks(ctx, domain.BacklogFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 2 {
		t.Fatalf("stored %d tasks, want one per project: %+v", len(tasks), tasks)
	}
}
