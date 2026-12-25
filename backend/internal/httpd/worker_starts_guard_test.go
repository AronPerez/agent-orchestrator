package httpd

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	projectsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/project"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
)

// startProjects is each project's workersMayStartWorkers setting.
type startProjects map[domain.ProjectID]bool

func (f startProjects) Get(_ context.Context, id domain.ProjectID) (projectsvc.GetResult, error) {
	return projectsvc.GetResult{Project: &projectsvc.Project{ID: id, Config: &domain.ProjectConfig{WorkersMayStartWorkers: f[id]}}}, nil
}

type unreadableProjects struct{}

func (unreadableProjects) Get(context.Context, domain.ProjectID) (projectsvc.GetResult, error) {
	return projectsvc.GetResult{}, errors.New("store unavailable")
}

type startBacklog []domain.BacklogTask

func (f startBacklog) List(_ context.Context, filter domain.BacklogFilter) ([]domain.BacklogTask, error) {
	return slices.DeleteFunc(slices.Clone(f), func(task domain.BacklogTask) bool {
		return filter.ProjectID != nil && task.ProjectID != *filter.ProjectID || filter.Status != nil && task.Status != *filter.Status
	}), nil
}

type startSchedules map[domain.AutomationID]domain.Automation

func (f startSchedules) Get(_ context.Context, id domain.AutomationID) (domain.Automation, error) {
	automation, ok := f[id]
	if !ok {
		return domain.Automation{}, errors.New("not found")
	}
	return automation, nil
}

// workerStartsRouter is a V2 (or V1) daemon where ao-2 is a worker of project p1's orchestrator.
func workerStartsRouter(mode domain.OrchestratorMode, projects startProjectReader) http.Handler {
	return guardedRouterWith(&workerGuard{
		mode: func(context.Context) domain.OrchestratorMode { return mode },
		orchestratedWorker: func(_ context.Context, id domain.SessionID) domain.ProjectID {
			if id == "ao-2" {
				return "p1"
			}
			return ""
		},
		projects: projects,
		backlog: startBacklog{
			{ID: "own", ProjectID: "p1", Status: domain.BacklogQueued},
			{ID: "other", ProjectID: "p2", Status: domain.BacklogQueued},
		},
		automations: startSchedules{
			"own":   {ID: "own", ProjectID: "p1", Kind: domain.KindWorker},
			"other": {ID: "other", ProjectID: "p2", Kind: domain.KindWorker},
			"orch":  {ID: "orch", ProjectID: "p1", Kind: domain.KindOrchestrator},
		},
	})
}

type workerStart struct{ method, path, body string }

// ownStarts stay with workers in ao-2's own project; otherStarts do not.
var ownStarts = []workerStart{
	{http.MethodPost, "/api/v1/sessions", `{"projectId":"p1","kind":"worker"}`},
	{http.MethodPost, "/api/v1/sessions", `{"projectId":"p1"}`},
	{http.MethodPost, "/api/v1/projects/p1/backlog", `{"prompt":"x"}`},
	{http.MethodDelete, "/api/v1/backlog/own", ""},
	{http.MethodPost, "/api/v1/backlog/own/bump", `{}`},
	{http.MethodPost, "/api/v1/automations", `{"projectId":"p1","kind":"worker"}`},
	{http.MethodPatch, "/api/v1/automations/own", `{"enabled":false}`},
	{http.MethodPatch, "/api/v1/automations/own", `{"kind":"worker"}`},
	{http.MethodDelete, "/api/v1/automations/own", ""},
	{http.MethodPost, "/api/v1/automations/own/run", ""},
}

var otherStarts = []workerStart{
	{http.MethodPost, "/api/v1/sessions", `{"projectId":"p2","kind":"worker"}`},
	{http.MethodPost, "/api/v1/sessions", `{"kind":"worker"}`},
	{http.MethodPost, "/api/v1/sessions", `{"projectId":"p1","kind":"orchestrator"}`},
	{http.MethodPost, "/api/v1/sessions", `not json`},
	{http.MethodPost, "/api/v1/projects/p2/backlog", `{"prompt":"x"}`},
	{http.MethodDelete, "/api/v1/backlog/other", ""},
	{http.MethodDelete, "/api/v1/backlog/missing", ""},
	{http.MethodPost, "/api/v1/backlog/other/bump", `{}`},
	{http.MethodPost, "/api/v1/automations", `{"projectId":"p2","kind":"worker"}`},
	{http.MethodPost, "/api/v1/automations", `{"projectId":"p1","kind":"orchestrator"}`},
	{http.MethodPatch, "/api/v1/automations/other", `{"enabled":false}`},
	{http.MethodPatch, "/api/v1/automations/orch", `{"enabled":false}`},
	{http.MethodPatch, "/api/v1/automations/own", `{"kind":"orchestrator"}`},
	{http.MethodDelete, "/api/v1/automations/other", ""},
	{http.MethodDelete, "/api/v1/automations/orch", ""},
	{http.MethodPost, "/api/v1/automations/other/run", ""},
	{http.MethodPost, "/api/v1/automations/missing/run", ""},
}

// cloudStarts stay with the orchestrator, whatever the project's setting says.
var cloudStarts = []workerStart{
	{http.MethodPost, "/api/v1/cloud-spawns", `{"projectId":"p1","kind":"worker"}`},
	{http.MethodPost, "/api/v1/cloud-spawns", `{"projectId":"p2","kind":"worker"}`},
	{http.MethodPost, "/api/v1/cloud-spawns", `{"projectId":"p1","kind":"orchestrator"}`},
}

const onlyTheOrchestratorStarts = "Only the orchestrator starts workers"

func wantRefused(t *testing.T, h http.Handler, call workerStart, says string) string {
	t.Helper()
	rec := guardedCall(t, h, call.method, call.path, "ao-2", call.body)
	got := rec.Body.String()
	if rec.Code != http.StatusForbidden || !strings.Contains(got, "ORCHESTRATOR_ONLY") || !strings.Contains(got, "--blocked") || !strings.Contains(got, says) {
		t.Errorf("%s %s %s = %d %s, want ORCHESTRATOR_ONLY with a next step saying %q", call.method, call.path, call.body, rec.Code, got, says)
	}
	return got
}

func TestWorkerGuardRefusesEveryStartWhenTheProjectDoesNotAllowWorkerStarts(t *testing.T) {
	for name, projects := range map[string]startProjectReader{
		"setting off":        startProjects{"p2": true},
		"setting unreadable": unreadableProjects{},
	} {
		t.Run(name, func(t *testing.T) {
			h := workerStartsRouter(domain.OrchestratorModeV2, projects)
			for _, call := range ownStarts {
				wantRefused(t, h, call, onlyTheOrchestratorStarts)
			}
		})
	}
}

func TestWorkerGuardLetsAWorkerStartWorkersInItsOwnProjectWhenAllowed(t *testing.T) {
	h := workerStartsRouter(domain.OrchestratorModeV2, startProjects{"p1": true})
	for _, call := range ownStarts {
		rec := guardedCall(t, h, call.method, call.path, "ao-2", call.body)
		if rec.Code != http.StatusOK || rec.Body.String() != call.body {
			t.Errorf("%s %s = %d %q, want 200 with the body intact", call.method, call.path, rec.Code, rec.Body.String())
		}
	}
	for _, call := range otherStarts {
		if got := wantRefused(t, h, call, "in its own project"); strings.Contains(got, onlyTheOrchestratorStarts) {
			t.Errorf("%s %s refusal still says only the orchestrator starts workers", call.method, call.path)
		}
	}
}

func TestWorkerGuardKeepsTheOrchestratorsOtherCommandsWhenWorkerStartsAreAllowed(t *testing.T) {
	h := workerStartsRouter(domain.OrchestratorModeV2, startProjects{"p1": true})
	for _, path := range []string{
		"/api/v1/orchestrators",
		"/api/v1/orchestrators/delegate",
		"/api/v1/sessions/ao-1/fork",
		"/api/v1/sessions/ao-1/follow-ups",
		"/api/v1/sessions/ao-1/follow-ups/fu-1/cancel",
		"/api/v1/projects/p1/routines/r1/pause",
		"/api/v1/projects/p1/orchestrator/ensure-chat",
	} {
		got := wantRefused(t, h, workerStart{http.MethodPost, path, `{}`}, "ao spawn")
		if strings.Contains(got, onlyTheOrchestratorStarts) {
			t.Errorf("POST %s refusal = %s, want it to match the project's setting", path, got)
		}
	}
}

func TestWorkerGuardKeepsACloudStartWithTheOrchestrator(t *testing.T) {
	for name, projects := range map[string]startProjects{"setting off": {}, "setting on": {"p1": true}} {
		t.Run(name, func(t *testing.T) {
			h := workerStartsRouter(domain.OrchestratorModeV2, projects)
			for _, call := range cloudStarts {
				wantRefused(t, h, call, "a Cloud start is for the orchestrator, not a worker.")
			}
		})
	}
}

// The setting is for orchestrated workers only: everyone else keeps what they have with it off.
func TestWorkerGuardLeavesTheOrchestratorStandaloneSessionsAndThePersonAsTheyAre(t *testing.T) {
	h := workerStartsRouter(domain.OrchestratorModeV2, startProjects{})
	for _, from := range []string{"", "ao-1", "standalone-1"} {
		for _, call := range slices.Concat(ownStarts, otherStarts, cloudStarts) {
			if rec := guardedCall(t, h, call.method, call.path, from, call.body); rec.Code != http.StatusOK {
				t.Errorf("%s %s from %q = %d, want 200", call.method, call.path, from, rec.Code)
			}
		}
	}
}

func TestWorkerGuardLeavesV1WorkersAsTheyAreWhateverTheSettingSays(t *testing.T) {
	for _, projects := range []startProjects{{}, {"p1": true}} {
		h := workerStartsRouter(domain.OrchestratorModeV1, projects)
		for _, call := range slices.Concat(ownStarts, otherStarts, cloudStarts) {
			if rec := guardedCall(t, h, call.method, call.path, "ao-2", call.body); rec.Code != http.StatusOK {
				t.Errorf("%v: %s %s from a V1 worker = %d, want 200", projects, call.method, call.path, rec.Code)
			}
		}
	}
}

// The router hands the guard the services it reads the setting and the targets from.
type routerStartProjects struct {
	projectsvc.Manager
	on startProjects
}

func (f routerStartProjects) Get(ctx context.Context, id domain.ProjectID) (projectsvc.GetResult, error) {
	return f.on.Get(ctx, id)
}

type routerStartBacklog struct{ controllers.BacklogService }

func (routerStartBacklog) List(ctx context.Context, filter domain.BacklogFilter) ([]domain.BacklogTask, error) {
	return startBacklog{{ID: "own", ProjectID: "p1", Status: domain.BacklogQueued}}.List(ctx, filter)
}

func (routerStartBacklog) Remove(context.Context, domain.BacklogTaskID) error { return nil }

type routerStartSchedules struct{ controllers.AutomationService }

func (routerStartSchedules) Get(context.Context, domain.AutomationID) (domain.Automation, error) {
	return domain.Automation{ID: "own", ProjectID: "p1", Kind: domain.KindWorker}, nil
}

func (routerStartSchedules) Delete(context.Context, domain.AutomationID) error { return nil }

type routerStartSessions struct {
	controllers.SessionService
	fake guardSessionsFake
}

func (f routerStartSessions) Get(ctx context.Context, id domain.SessionID) (domain.Session, error) {
	return f.fake.Get(ctx, id)
}

func (f routerStartSessions) List(ctx context.Context, filter sessionsvc.ListFilter) ([]domain.Session, error) {
	return f.fake.List(ctx, filter)
}

func TestRouterOpensWorkerStartsFromTheProjectsSetting(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		r := NewRouterWithControl(config.Config{}, nil, nil, APIDeps{
			OrchestratorMode: func(context.Context) domain.OrchestratorMode { return domain.OrchestratorModeV2 },
			Sessions: routerStartSessions{fake: guardSessionsFake{
				sessions:      map[domain.SessionID]domain.Session{"ao-2": guardSession("ao-2", domain.KindWorker, "p1", "")},
				orchestrators: map[domain.ProjectID]bool{"p1": true},
			}},
			Projects:    routerStartProjects{on: startProjects{"p1": allowed}},
			Backlog:     routerStartBacklog{},
			Automations: routerStartSchedules{},
		}, ControlDeps{})
		for _, path := range []string{"/api/v1/backlog/own", "/api/v1/automations/own"} {
			rec := guardedCall(t, r, http.MethodDelete, path, "ao-2", "")
			if refused := rec.Code == http.StatusForbidden; refused == allowed {
				t.Errorf("allowed=%v: DELETE %s from a worker = %d %s", allowed, path, rec.Code, rec.Body.String())
			}
		}
	}
}
