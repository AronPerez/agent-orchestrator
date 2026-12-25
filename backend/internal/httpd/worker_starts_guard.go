package httpd

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	projectsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/project"
)

type startProjectReader interface {
	Get(ctx context.Context, id domain.ProjectID) (projectsvc.GetResult, error)
}

type startBacklogReader interface {
	List(ctx context.Context, filter domain.BacklogFilter) ([]domain.BacklogTask, error)
}

type startScheduleReader interface {
	Get(ctx context.Context, id domain.AutomationID) (domain.Automation, error)
}

// workerStartRoutes are the orchestrator-only commands a project's workersMayStartWorkers setting
// opens to its own workers. Each reports whether the request stays with workers in that project.
var workerStartRoutes = map[string]func(*workerGuard, *http.Request, *chi.Context, domain.ProjectID) bool{
	"POST /api/v1/sessions":                       (*workerGuard).startsOwnWorker,
	"POST /api/v1/cloud-spawns":                   (*workerGuard).startsOwnWorker,
	"POST /api/v1/projects/{id}/backlog":          (*workerGuard).queuesInOwnProject,
	"DELETE /api/v1/backlog/{taskId}":             (*workerGuard).ownQueuedTask,
	"POST /api/v1/backlog/{taskId}/bump":          (*workerGuard).ownQueuedTask,
	"POST /api/v1/automations":                    (*workerGuard).startsOwnWorker,
	"PATCH /api/v1/automations/{automationId}":    (*workerGuard).ownWorkerSchedule,
	"DELETE /api/v1/automations/{automationId}":   (*workerGuard).ownWorkerSchedule,
	"POST /api/v1/automations/{automationId}/run": (*workerGuard).ownWorkerSchedule,
}

// workerStartsAllowed reads the project's setting. Anything uncertain is not allowed.
func (g *workerGuard) workerStartsAllowed(ctx context.Context, project domain.ProjectID) bool {
	if g.projects == nil {
		return false
	}
	res, err := g.projects.Get(ctx, project)
	return err == nil && res.Project != nil && res.Project.Config != nil && res.Project.Config.WorkersMayStartWorkers
}

// startsOwnWorker reads a start of a session or a new schedule. An empty kind starts a worker.
func (g *workerGuard) startsOwnWorker(r *http.Request, _ *chi.Context, own domain.ProjectID) bool {
	var req struct {
		ProjectID domain.ProjectID   `json:"projectId"`
		Kind      domain.SessionKind `json:"kind"`
	}
	return readsAs(r, &req) && req.ProjectID == own && (req.Kind == "" || req.Kind == domain.KindWorker)
}

func (g *workerGuard) queuesInOwnProject(_ *http.Request, rctx *chi.Context, own domain.ProjectID) bool {
	return domain.ProjectID(rctx.URLParam("id")) == own
}

func (g *workerGuard) ownQueuedTask(r *http.Request, rctx *chi.Context, own domain.ProjectID) bool {
	if g.backlog == nil {
		return false
	}
	queued, id := domain.BacklogQueued, domain.BacklogTaskID(rctx.URLParam("taskId"))
	// No limit of its own: the default page could leave the task out.
	tasks, err := g.backlog.List(r.Context(), domain.BacklogFilter{ProjectID: &own, Status: &queued, Limit: math.MaxInt32})
	return err == nil && slices.ContainsFunc(tasks, func(task domain.BacklogTask) bool { return task.ID == id })
}

// ownWorkerSchedule reports a schedule of this project that starts workers, and keeps doing so.
func (g *workerGuard) ownWorkerSchedule(r *http.Request, rctx *chi.Context, own domain.ProjectID) bool {
	if g.automations == nil {
		return false
	}
	schedule, err := g.automations.Get(r.Context(), domain.AutomationID(rctx.URLParam("automationId")))
	if err != nil || schedule.ProjectID != own || schedule.Kind != domain.KindWorker {
		return false
	}
	if r.Method != http.MethodPatch {
		return true
	}
	var req struct {
		Kind *domain.SessionKind `json:"kind"`
	}
	return readsAs(r, &req) && (req.Kind == nil || *req.Kind == domain.KindWorker)
}

// readsAs decodes the body into out and leaves it for the handler.
func readsAs(r *http.Request, out any) bool {
	body, err := peekBody(r)
	return err == nil && json.Unmarshal(body, out) == nil
}

// workerRefusal is what an orchestrated worker is told, and matches its project's setting.
func workerRefusal(command string, startsAllowed, isStart bool) string {
	switch {
	case !startsAllowed:
		return command + " is for the orchestrator, not a worker. Only the orchestrator starts workers and sets follow-ups. " +
			"If the work needs another worker, report --blocked with what is needed. For help inside this task, use ao subagent start."
	case isStart:
		return command + " is open to a worker only for workers in its own project. For anything else, report --blocked with what is needed."
	default:
		return command + " is for the orchestrator, not a worker. You can start a worker in your own project with ao spawn. " +
			"For anything else, report --blocked with what is needed. For help inside this task, use ao subagent start."
	}
}
