package httpd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
)

// orchestratorOnlyRoutes are the commands only an Orchestrator V2 orchestrator runs:
// starting or queuing sessions (ao spawn, fork, delegate), the queue and schedules, its follow-ups,
// ending its wakes, and pausing its routines. A project can open some of them: see workerStartRoutes.
var orchestratorOnlyRoutes = map[string]string{
	"POST /api/v1/sessions":                                            "ao spawn",
	"POST /api/v1/projects/{id}/backlog":                               "queuing a worker",
	"POST /api/v1/cloud-spawns":                                        "a Cloud start",
	"POST /api/v1/orchestrators":                                       "starting an orchestrator",
	"POST /api/v1/orchestrators/delegate":                              "delegating a task",
	"POST /api/v1/sessions/{sessionId}/fork":                           "forking a session",
	"POST /api/v1/sessions/{sessionId}/follow-ups":                     "ao follow-up",
	"POST /api/v1/sessions/{sessionId}/follow-ups/{followUpId}/cancel": "ao follow-up cancel",
	"POST /api/v1/projects/{id}/routines/{routineId}/pause":            "ao orchestrator routine pause",
	"POST /api/v1/projects/{id}/follow-ups/{followUpId}/cancel":        "canceling a follow-up",
	"POST /api/v1/projects/{id}/follow-ups":                            "setting a follow-up",
	"PATCH /api/v1/projects/{id}/follow-ups/{followUpId}":              "changing a follow-up",
	"POST /api/v1/projects/{id}/orchestrator/ensure-chat":              "starting the orchestrator chat",
	"DELETE /api/v1/backlog/{taskId}":                                  "removing a queued task",
	"POST /api/v1/backlog/{taskId}/bump":                               "moving a queued task",
	"POST /api/v1/automations":                                         "creating a schedule",
	"PATCH /api/v1/automations/{automationId}":                         "changing a schedule",
	"DELETE /api/v1/automations/{automationId}":                        "deleting a schedule",
	"POST /api/v1/automations/{automationId}/run":                      "running a schedule",
}

// projectAdminRoutes add, remove, move or re-wire projects and their repos. In
// Orchestrator V2 the user does that in the app; no agent session does.
// The config routes stay open to agents. The project service refuses an agent's
// change to permissions, env or hooks there, and leaves rules, routines and the
// other orchestrator settings to the project's own orchestrator.
var projectAdminRoutes = map[string]string{
	"POST /api/v1/projects":                      "ao project add",
	"POST /api/v1/projects/clone":                "cloning a project",
	"POST /api/v1/projects/clone/prepare":        "cloning a project",
	"POST /api/v1/projects/clone/prepare/stream": "cloning a project",
	"POST /api/v1/sessions/move/clone":           "cloning a project",
	"POST /api/v1/projects/initialize":           "creating a project",
	"DELETE /api/v1/projects/{id}":               "ao project rm",
	"POST /api/v1/projects/{id}/move":            "moving a project",
	"POST /api/v1/projects/{id}/repos":           "ao project repo add",
	"PATCH /api/v1/projects/{id}/repos/{name}":   "changing a project repo",
	"DELETE /api/v1/projects/{id}/repos/{name}":  "ao project repo rm",
	"PATCH /api/v1/projects/{id}/permissions":    "changing the permission mode",
	"DELETE /api/v1/projects/{id}/permissions":   "changing the permission mode",
	"POST /api/v1/repo-setup/apply":              "setting up a repo",
	"POST /api/v1/repo-setup/apply/stream":       "setting up a repo",
}

// harnessDefaultRoute changes an agent's app-wide defaults: its permission mode,
// and also its default model, effort and offered models.
const harnessDefaultRoute = "PATCH /api/v1/settings/harness-defaults/{agent}"

// userSettingRoutes decide what agents may do on this machine: the app-wide
// permission defaults, the orchestrator mode, machine access, agent tokens and
// who a session reports to.
// Only the user changes them, with both orchestrator modes. The one exception:
// with V1 an agent may set an agent's default model, effort and offered models.
var userSettingRoutes = map[string]string{
	"PATCH /api/v1/settings/background-ci":                "changing Background CI",
	harnessDefaultRoute:                                   "changing an agent's default permission mode",
	"PATCH /api/v1/settings/orchestrator-mode":            "changing the orchestrator mode",
	"PATCH /api/v1/settings/computer-use":                 "changing computer use",
	"PATCH /api/v1/settings/claude-in-chrome":             "changing browser access",
	"PUT /api/v1/received-skills/{device}/{folder}":       "changing the skills shared with this computer",
	"DELETE /api/v1/received-skills/{device}/{folder}":    "changing the skills shared with this computer",
	"DELETE /api/v1/received-skills/{device}":             "changing the skills shared with this computer",
	"POST /api/v1/cloud-access-requests/{cloudSessionId}": "letting a Cloud session use this computer",
	"POST /api/v1/access/tokens":                          "ao token create",
	"DELETE /api/v1/access/tokens/{tokenId}":              "ao token revoke",
	"PUT /api/v1/sessions/{sessionId}/manager":            "changing who a session reports to",
}

// switchRoutes move a session to another agent or account, or resume it there. In Orchestrator V2 an
// orchestrator or its worker switches only itself and the sessions it started.
var switchRoutes = map[string]bool{
	"POST /api/v1/sessions/{sessionId}/provider-switch":                  true,
	"POST /api/v1/sessions/{sessionId}/conversation/fresh-session":       true,
	"POST /api/v1/sessions/{sessionId}/conversation/switch-and-continue": true,
	"POST /api/v1/sessions/{sessionId}/conversation/usage-limit/resume":  true,
	"PUT /api/v1/agents/accounts/sessions/{sessionId}":                   true,
}

// workerGuard refuses an agent's change to the user's app-wide settings with both modes. In
// Orchestrator V2 it also refuses agents project administration, and an orchestrator's worker
// the orchestrator-only commands: only the orchestrator starts workers, unless the project lets
// its workers start workers in it. A worker still starts its own subagents, and a standalone
// session, in a project with no orchestrator, may start workers.
type workerGuard struct {
	routes chi.Routes
	mode   func(context.Context) domain.OrchestratorMode
	// loadMode is mode with its read error, for refusals that must not read a failure as V1. Nil falls back to mode.
	loadMode func(context.Context) (domain.OrchestratorMode, error)
	// orchestratedWorker returns the project of a worker session in a project with a live
	// orchestrator, or of the worker a subagent acts for; "" for every other session.
	orchestratedWorker func(context.Context, domain.SessionID) domain.ProjectID
	// What the guard reads to open starts to a project's own workers. Nil refuses them.
	projects    startProjectReader
	backlog     startBacklogReader
	automations startScheduleReader
	maySwitch   func(ctx context.Context, caller, target domain.SessionID) (bool, error)
}

func (g *workerGuard) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := caller.From(r.Context())
		if id == "" {
			next.ServeHTTP(w, r)
			return
		}
		rctx := chi.NewRouteContext()
		if !g.routes.Match(rctx, r.Method, routePath(r)) {
			next.ServeHTTP(w, r)
			return
		}
		route := r.Method + " " + rctx.RoutePattern()
		// These are refused whatever the orchestrator mode, so it is not read.
		if command, ok := userSettingRoutes[route]; ok && (route != harnessDefaultRoute || changesPermissions(r)) {
			envelope.WriteAPIError(w, r, http.StatusForbidden, "forbidden", "SETTINGS_USER_ONLY", settingsRefusal(command), nil)
			return
		}
		if g.mode == nil {
			next.ServeHTTP(w, r)
			return
		}
		if code, message := userOnly(r, route); code != "" {
			mode, err := g.currentMode(r.Context())
			if err != nil {
				envelope.WriteError(w, r, err)
				return
			}
			if mode == domain.OrchestratorModeV2 {
				envelope.WriteAPIError(w, r, http.StatusForbidden, "forbidden", code, message, nil)
				return
			}
		}
		if g.maySwitch != nil && switchRoutes[r.Method+" "+rctx.RoutePattern()] {
			mode, err := g.currentMode(r.Context())
			allowed := true
			if err == nil && mode == domain.OrchestratorModeV2 {
				target := rctx.URLParam("sessionId")
				if unescaped, unescapeErr := url.PathUnescape(target); unescapeErr == nil {
					target = unescaped
				}
				// The account route trims the id too.
				allowed, err = g.maySwitch(r.Context(), domain.SessionID(id), domain.SessionID(strings.TrimSpace(target)))
			}
			if err != nil {
				envelope.WriteError(w, r, err)
				return
			}
			if !allowed {
				envelope.WriteAPIError(w, r, http.StatusForbidden, "forbidden", "NOT_YOUR_WORKER",
					"That session is not one of your workers. An agent can switch only itself and the sessions it started. Ask the user to switch this one.", nil)
				return
			}
		}
		if g.orchestratedWorker == nil {
			next.ServeHTTP(w, r)
			return
		}
		command, guarded := orchestratorOnlyRoutes[route]
		if !guarded || g.mode(r.Context()).WithDefault() != domain.OrchestratorModeV2 {
			next.ServeHTTP(w, r)
			return
		}
		project := g.orchestratedWorker(r.Context(), domain.SessionID(id))
		if project == "" {
			next.ServeHTTP(w, r)
			return
		}
		if rctx.RoutePattern() == "/api/v1/sessions" && subagentSpawn(r) {
			next.ServeHTTP(w, r)
			return
		}
		allowed := g.workerStartsAllowed(r.Context(), project)
		inOwnProject, isStart := workerStartRoutes[route]
		if allowed && isStart && inOwnProject(g, r, rctx, project) {
			next.ServeHTTP(w, r)
			return
		}
		envelope.WriteAPIError(w, r, http.StatusForbidden, "forbidden", "ORCHESTRATOR_ONLY", workerRefusal(command, allowed, isStart), nil)
	})
}

func (g *workerGuard) currentMode(ctx context.Context) (domain.OrchestratorMode, error) {
	if g.loadMode == nil {
		return g.mode(ctx).WithDefault(), nil
	}
	mode, err := g.loadMode(ctx)
	return mode.WithDefault(), err
}

// userOnly names why an agent may not make this request in Orchestrator V2, or "".
func userOnly(r *http.Request, route string) (code, message string) {
	if command, ok := projectAdminRoutes[route]; ok {
		return "PROJECT_ADMIN_USER_ONLY", command + " is not available to agents in Orchestrator V2. Ask the user to change projects and repos in the app."
	}
	if command, ok := userSettingRoutes[route]; ok {
		return "SETTINGS_USER_ONLY", settingsRefusal(command)
	}
	switch route {
	case "POST /api/v1/sessions/{sessionId}/provider-switch", "POST /api/v1/sessions/{sessionId}/conversation/fresh-session",
		"POST /api/v1/sessions/{sessionId}/conversation/switch-and-continue":
		if !switchLoosens(r) {
			return "", ""
		}
		return "SWITCH_PERMISSION_USER_ONLY", "An agent can switch a session to auto or a stricter permission mode in Orchestrator V2, not to one that bypasses permissions. Ask the user to do it in the app."
	}
	if route == "PATCH /api/v1/sessions/{sessionId}/conversation/config-options/{configId}" && configOptionLoosens(r) {
		return "SWITCH_PERMISSION_USER_ONLY", "An agent can switch a session to auto or a stricter permission mode in Orchestrator V2, not to one that bypasses permissions. Ask the user to do it in the app."
	}
	return "", ""
}

func settingsRefusal(command string) string {
	return command + " is not available to agents. Ask the user to do it in the app."
}

// changesPermissions reports an agent-default change that names a permission mode, or that
// cannot be read. It decodes what the handler decodes, so it matches the same field names.
func changesPermissions(r *http.Request) bool {
	body, err := peekBody(r)
	if err != nil {
		return true
	}
	var req controllers.UpdateHarnessDefaultRequest
	return json.Unmarshal(body, &req) != nil || req.Permissions != nil
}

// switchLoosens reports a session switch that asks for more than Auto, or that cannot be read.
func switchLoosens(r *http.Request) bool {
	body, err := peekBody(r)
	if err != nil {
		return true
	}
	var req struct {
		TargetHarness  domain.AgentHarness   `json:"targetHarness"`
		PermissionMode domain.PermissionMode `json:"permissionMode"`
		ConfigOptions  map[string]struct {
			Value   string `json:"value"`
			Enabled *bool  `json:"enabled"`
		} `json:"configOptions"`
	}
	if json.Unmarshal(body, &req) != nil || domain.AgentHarness(strings.TrimSpace(string(req.TargetHarness))) == domain.HarnessUnreal {
		return true
	}
	targetHarness := domain.AgentHarness(strings.TrimSpace(string(req.TargetHarness)))
	for rawKey, opt := range req.ConfigOptions {
		key := strings.TrimSpace(rawKey)
		if !isPermissionModeConfigID(key) {
			continue
		}
		if opt.Enabled != nil || !configOptionModeSafe(opt.Value, targetHarness, true) {
			return true
		}
	}
	mode := domain.PermissionMode(strings.TrimSpace(string(req.PermissionMode)))
	switch mode {
	case "", domain.PermissionModeAcceptEdits, domain.PermissionModeAuto:
		return false
	}
	// "default" asks on most agents and is full access on Codex; with no agent named it could be either.
	return targetHarness == "" || domain.PortablePermissionMode(targetHarness, mode) == domain.PermissionModeBypassPermissions
}

func configOptionLoosens(r *http.Request) bool {
	configID := strings.TrimSpace(configIDFromPath(r.URL.Path))
	if !isPermissionModeConfigID(configID) {
		return false
	}
	body, err := peekBody(r)
	if err != nil {
		return true
	}
	var req struct {
		Value   string `json:"value"`
		Enabled *bool  `json:"enabled"`
	}
	if json.Unmarshal(body, &req) != nil || req.Enabled != nil {
		return true
	}
	return !configOptionModeSafe(req.Value, "", false)
}

func configIDFromPath(path string) string {
	idx := strings.LastIndex(path, "/")
	if idx < 0 {
		return ""
	}
	return path[idx+1:]
}

func isPermissionModeConfigID(id string) bool {
	return strings.EqualFold(id, "mode") || strings.EqualFold(id, "permissions-mode")
}

func configOptionModeSafe(raw string, targetHarness domain.AgentHarness, requireKnownTargetForDefault bool) bool {
	value := strings.TrimSpace(raw)
	switch value {
	case "manual", "acceptEdits", "accept-edits", "auto_edit", "auto-accept", "auto", "plan", "dontAsk",
		"ao-default", "ao-accept-edits", "ao-auto", "ao-auto-approve", "build":
		return true
	case "default":
		if requireKnownTargetForDefault {
			return targetHarness != "" && targetHarness != domain.HarnessCodex
		}
		return true
	default:
		// Refuse bypassPermissions, ao-bypass, bypass, yolo, empty, and any unrecognized mode.
		return false
	}
}

// subagentSpawn reports a session start for a subagent, which a worker may make. It reads as much
// as the session controller accepts and hands the handler the whole body: what it read, then the rest.
func subagentSpawn(r *http.Request) bool {
	body, err := peekBody(r)
	if err != nil {
		return false
	}
	var req struct {
		Kind domain.SessionKind `json:"kind"`
	}
	return json.Unmarshal(body, &req) == nil && req.Kind == domain.KindSubagent
}

// peekBody reads as much of the body as the session controller accepts and puts it back for the handler.
func peekBody(r *http.Request) ([]byte, error) {
	original := r.Body
	body, err := io.ReadAll(io.LimitReader(original, controllers.MaxSpawnBodyBytes))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(body), original), original}
	return body, err
}

// guardSessions is what the worker guard reads about sessions.
type guardSessions interface {
	Get(ctx context.Context, id domain.SessionID) (domain.Session, error)
	List(ctx context.Context, filter sessionsvc.ListFilter) ([]domain.Session, error)
}

// orchestratedWorkerCheck returns the project of a worker in a project with a live orchestrator, or
// of a subagent of one: a worker's subagent acts for that worker, so it gets what the worker gets.
func orchestratedWorkerCheck(sessions guardSessions) func(context.Context, domain.SessionID) domain.ProjectID {
	return func(ctx context.Context, id domain.SessionID) domain.ProjectID {
		rec, err := sessions.Get(ctx, id)
		// A subagent may start subagents of its own: walk up to the session they all act for.
		seen := map[domain.SessionID]bool{id: true}
		for err == nil && rec.Kind == domain.KindSubagent && rec.ParentSessionID != "" {
			if seen[rec.ParentSessionID] {
				return ""
			}
			seen[rec.ParentSessionID] = true
			rec, err = sessions.Get(ctx, rec.ParentSessionID)
		}
		if err != nil || rec.Kind != domain.KindWorker || rec.ProjectID == "" {
			return ""
		}
		active := true
		orchestrators, err := sessions.List(ctx, sessionsvc.ListFilter{ProjectID: rec.ProjectID, Active: &active, OrchestratorOnly: true})
		if err != nil || len(orchestrators) == 0 {
			return ""
		}
		return rec.ProjectID
	}
}

// maySwitchCheck lets an orchestrator, its worker or their subagent switch itself and the
// sessions it started; an orchestrator also those of the ended orchestrator it replaced.
// A session in a project with no orchestrator is not held to this. A caller whose owner
// cannot be told is; one that cannot be read is an error.
func maySwitchCheck(sessions interface {
	guardSessions
	GetRecord(ctx context.Context, id domain.SessionID) (domain.SessionRecord, error)
}) func(context.Context, domain.SessionID, domain.SessionID) (bool, error) {
	record := func(ctx context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
		rec, err := sessions.GetRecord(ctx, id)
		var apiErr *apierr.Error
		if errors.As(err, &apiErr) && apiErr.Kind == apierr.KindNotFound {
			return rec, false, nil
		}
		return rec, err == nil, err
	}
	standalone := func(ctx context.Context, rec domain.SessionRecord) (bool, error) {
		seen := map[domain.SessionID]bool{rec.ID: true}
		for rec.Kind == domain.KindSubagent {
			parent, found, err := record(ctx, rec.ParentSessionID)
			if err != nil || !found || seen[parent.ID] {
				return false, err
			}
			seen[parent.ID] = true
			rec = parent
		}
		if rec.Kind != domain.KindWorker || rec.ProjectID == "" {
			return rec.Kind == domain.KindWorker, nil
		}
		active := true
		orchestrators, err := sessions.List(ctx, sessionsvc.ListFilter{ProjectID: rec.ProjectID, Active: &active, OrchestratorOnly: true})
		return err == nil && len(orchestrators) == 0, err
	}
	return func(ctx context.Context, from, to domain.SessionID) (bool, error) {
		if from == to {
			return true, nil
		}
		self, found, err := record(ctx, from)
		if err != nil {
			return false, err
		}
		if found {
			if free, err := standalone(ctx, self); free || err != nil {
				return free, err
			}
		}
		// An unknown target goes on, for the route's own 404.
		target, targetFound, err := record(ctx, to)
		if err != nil || !targetFound || target.ParentSessionID == from {
			return err == nil, err
		}
		if !found || self.Kind != domain.KindOrchestrator || self.ProjectID == "" || target.ParentSessionID == "" || target.ProjectID != self.ProjectID {
			return false, nil
		}
		parent, found, err := record(ctx, target.ParentSessionID)
		return found && parent.Kind == domain.KindOrchestrator && parent.IsTerminated && parent.ProjectID == self.ProjectID, err
	}
}
