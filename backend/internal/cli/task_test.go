package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	backlogsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/backlog"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestParseTaskID(t *testing.T) {
	cases := []struct {
		raw     string
		want    taskID
		wantErr bool
	}{
		{raw: "repo-1", want: taskID{session: "repo-1"}},
		{raw: " repo-2:7a1f-turn ", want: taskID{session: "repo-2", turn: "7a1f-turn"}},
		{raw: "repo-2:a:b", want: taskID{session: "repo-2", turn: "a:b"}},
		{raw: "repo-2 : t1 ", want: taskID{session: "repo-2", turn: "t1"}},
		{raw: "", wantErr: true},
		{raw: "bad id", wantErr: true},
		{raw: "repo-2:", wantErr: true},
		{raw: ":turn", wantErr: true},
	}
	for _, tc := range cases {
		got, err := parseTaskID(tc.raw)
		if tc.wantErr {
			var ue usageError
			if !errors.As(err, &ue) {
				t.Errorf("parseTaskID(%q) err = %v, want usage error", tc.raw, err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("parseTaskID(%q) = %+v, %v; want %+v", tc.raw, got, err, tc.want)
		}
		if want := tc.want.session + map[bool]string{true: ":" + tc.want.turn, false: ""}[tc.want.turn != ""]; got.String() != want {
			t.Errorf("taskID(%q).String() = %q, want %q", tc.raw, got.String(), want)
		}
	}
}

func decodeTaskConversation(t *testing.T, raw string) *taskConversation {
	t.Helper()
	var conv taskConversation
	if err := json.Unmarshal([]byte(raw), &conv); err != nil {
		t.Fatalf("decode conversation: %v", err)
	}
	return &conv
}

func TestEvaluateTask(t *testing.T) {
	chat := taskSession{ID: "repo-1", Mode: "chat", ProvisionState: "ready"}
	tui := func(activity string) taskSession {
		s := taskSession{ID: "repo-1", Mode: "tui", ProvisionState: "ready"}
		s.Activity.State = activity
		return s
	}
	blocked := chat
	blocked.Activity.State = "blocked"

	cases := []struct {
		name        string
		sess        taskSession
		conv        string
		turn        string
		wantStatus  string
		wantReason  string
		wantCode    string
		wantSpawned []string
	}{
		{name: "archived with no readable history", sess: taskSession{ID: "repo-1", IsTerminated: true}, wantStatus: taskStatusFailed, wantReason: "archived"},
		{name: "provision failed", sess: taskSession{ID: "repo-1", ProvisionState: "failed", ProvisionError: "default branch is unresolved"}, wantStatus: taskStatusFailed, wantReason: "default branch is unresolved"},
		{name: "provisioning", sess: taskSession{ID: "repo-1", ProvisionState: "provisioning"}, wantStatus: taskStatusStarting},
		{name: "tui active", sess: tui("active"), wantStatus: taskStatusRunning},
		{name: "tui blocked", sess: tui("blocked"), wantStatus: taskStatusNeedsInput},
		// At its prompt before and after the task looks the same, so never "done".
		{name: "tui at its prompt", sess: tui("waiting_input"), wantStatus: taskStatusStarting},
		{name: "tui exited", sess: tui("exited"), wantStatus: taskStatusFailed},
		{name: "tui idle", sess: tui("idle"), wantStatus: taskStatusStarting},
		{name: "no turns yet", sess: chat, conv: `{"turns":[]}`, wantStatus: taskStatusStarting},
		{name: "first turn queued", sess: chat, conv: `{"turns":[{"id":"t1","state":"queued"}]}`, wantStatus: taskStatusQueued},
		{name: "first turn running", sess: chat, conv: `{"turns":[{"id":"t1","state":"running"}]}`, wantStatus: taskStatusRunning},
		{name: "first turn completed", sess: chat, conv: `{"turns":[{"id":"t1","state":"completed"}]}`, wantStatus: taskStatusDone},
		{
			name: "signed out", sess: chat,
			conv:       `{"turns":[{"id":"t1","state":"failed","failureCode":"auth_required","errorMessage":"Not logged in · Please run /login"}]}`,
			wantStatus: taskStatusFailed, wantReason: "Not logged in · Please run /login (auth_required)", wantCode: "auth_required",
		},
		{name: "provider key missing", sess: chat, conv: `{"turns":[{"id":"t1","state":"failed","failureCode":"provider_key_missing"}]}`, wantStatus: taskStatusFailed, wantCode: "provider_key_missing"},
		{name: "interrupted", sess: chat, conv: `{"turns":[{"id":"t1","state":"interrupted"}]}`, wantStatus: taskStatusFailed, wantReason: "interrupted"},
		{name: "cancelled", sess: chat, conv: `{"turns":[{"id":"t1","state":"cancelled"}]}`, wantStatus: taskStatusFailed, wantReason: "cancelled"},
		{
			name: "re-auth event before any turn", sess: chat,
			conv:       `{"turns":[],"activities":[{"activityKind":"system","status":"completed","detail":{"event":"auth.reauth_required"}}]}`,
			wantStatus: taskStatusFailed, wantCode: "auth_required",
		},
		{
			name: "retried turn follows the retry", sess: chat,
			conv:       `{"turns":[{"id":"t1","state":"failed","failureCode":"auth_required"},{"id":"t2","state":"running","retryOfTurnId":"t1"}]}`,
			wantStatus: taskStatusRunning,
		},
		{
			name: "pending approval", sess: chat,
			conv:       `{"turns":[{"id":"t1","state":"running"}],"activities":[{"turnId":"t1","activityKind":"approval","status":"pending"}]}`,
			wantStatus: taskStatusNeedsInput,
		},
		// The session state is read before the conversation and may describe an
		// earlier turn, so a chat task relies on its own turn's pending activity.
		{name: "session blocked without a pending activity on the turn", sess: blocked, conv: `{"turns":[{"id":"t1","state":"running"}]}`, wantStatus: taskStatusRunning},
		{
			name: "a failed attempt's stale approval does not block its retry", sess: chat, turn: "t1",
			conv:       `{"turns":[{"id":"t1","state":"failed"},{"id":"t2","state":"running","retryOfTurnId":"t1"}],"activities":[{"turnId":"t1","activityKind":"approval","status":"pending"}]}`,
			wantStatus: taskStatusRunning,
		},
		{
			name: "a later turn's approval does not reopen a finished task", sess: blocked, turn: "t1",
			conv:       `{"turns":[{"id":"t1","state":"completed"},{"id":"t2","state":"running"}],"activities":[{"turnId":"t2","activityKind":"approval","status":"pending"}]}`,
			wantStatus: taskStatusDone,
		},
		{
			name: "needs input keeps the workers the turn started", sess: chat, turn: "t1",
			conv: `{"turns":[{"id":"t1","state":"running"}],"activities":[
				{"turnId":"t1","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-4"}},
				{"turnId":"t1","activityKind":"user_input","status":"pending"}]}`,
			wantStatus: taskStatusNeedsInput, wantSpawned: []string{"repo-4"},
		},
		{
			name: "workers from every attempt of a retried task", sess: chat, turn: "t1",
			conv: `{"turns":[{"id":"t1","state":"failed"},{"id":"t0","state":"completed"},{"id":"t2","state":"running","retryOfTurnId":"t1"}],"activities":[
				{"turnId":"t1","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-4"}},
				{"turnId":"t0","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-3"}},
				{"turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-5"}}]}`,
			wantStatus: taskStatusRunning, wantSpawned: []string{"repo-4", "repo-5"},
		},
		{
			name: "orchestrator turn picks the named turn", sess: chat, turn: "t2",
			conv:       `{"turns":[{"id":"t1","state":"completed"},{"id":"t2","state":"running"}]}`,
			wantStatus: taskStatusRunning,
		},
		{
			// With the whole history loaded, a named turn that is not in it is a
			// wrong task id, not an agent that has yet to start.
			name: "named turn absent from the full history", sess: chat, turn: "t9",
			conv:       `{"turns":[{"id":"t1","state":"running"}]}`,
			wantStatus: taskStatusFailed, wantReason: "turn t9 is not in session repo-1's history",
		},
		{
			name: "missing named turn wins over a sign-in event", sess: chat, turn: "t9",
			conv:       `{"turns":[{"id":"t1","state":"completed"}],"activities":[{"activityKind":"system","status":"completed","detail":{"event":"auth.reauth_required"}}]}`,
			wantStatus: taskStatusFailed, wantReason: "turn t9 is not in session repo-1's history",
		},
		{
			name: "named turn not in the loaded page yet", sess: chat, turn: "t9",
			conv:       `{"hasMoreBefore":true,"turns":[{"id":"t1","state":"running"}]}`,
			wantStatus: taskStatusStarting,
		},
		{
			name: "archived after the turn completed stays done", sess: taskSession{ID: "repo-1", Mode: "chat", ProvisionState: "ready", IsTerminated: true},
			conv:       `{"turns":[{"id":"t1","state":"completed"}]}`,
			wantStatus: taskStatusDone,
		},
		{
			name: "archived before the turn finished fails", sess: taskSession{ID: "repo-1", Mode: "chat", ProvisionState: "ready", IsTerminated: true},
			conv:       `{"turns":[{"id":"t1","state":"running"}]}`,
			wantStatus: taskStatusFailed, wantReason: "archived before the task finished",
		},
		{
			name: "batched turn follows the turn that delivered it", sess: chat, turn: "t3",
			conv:       `{"batchedDeliveries":[{"turnId":"t3","deliveredWithTurnId":"t2"}],"turns":[{"id":"t2","state":"completed"}]}`,
			wantStatus: taskStatusDone,
		},
		{
			name: "orchestrator lists the workers it spawned", sess: chat, turn: "t2",
			conv: `{"turns":[{"id":"t2","state":"completed"}],"activities":[
				{"turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-4"}},
				{"turnId":"t1","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-3"}},
				{"turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.renamed","targetSessionId":"repo-5"}}]}`,
			wantStatus: taskStatusDone, wantSpawned: []string{"repo-4"},
		},
		{
			// Older history existing says nothing about the task's own turn.
			name: "first turn not loaded", sess: chat,
			conv:       `{"hasMoreBefore":true,"turns":[{"id":"t50","state":"running"}]}`,
			wantStatus: taskStatusStarting,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var conv *taskConversation
			if tc.conv != "" {
				conv = decodeTaskConversation(t, tc.conv)
			}
			got := evaluateTaskTurn(tc.sess, conv, tc.turn, false)
			if got.status != tc.wantStatus {
				t.Fatalf("status = %q (%s), want %q", got.status, got.reason, tc.wantStatus)
			}
			if tc.wantReason != "" && !strings.Contains(got.reason, tc.wantReason) {
				t.Fatalf("reason = %q, want it to contain %q", got.reason, tc.wantReason)
			}
			if got.failureCode != tc.wantCode {
				t.Fatalf("failureCode = %q, want %q", got.failureCode, tc.wantCode)
			}
			if !reflect.DeepEqual(got.spawned, tc.wantSpawned) {
				t.Fatalf("spawned = %v, want %v", got.spawned, tc.wantSpawned)
			}
		})
	}
}

// taskDaemon is a scripted daemon for `ao task` command tests.
type taskDaemon struct {
	mu         sync.Mutex
	lastQuery  string
	allQueries []string
	requests   []string
	bodies     map[string]string
	// routes maps "METHOD /path" to a status and body.
	routes map[string]func() (int, string)
	// taskRoute serves GET /sessions/{id}/task with the daemon's evaluator.
	taskRoute bool
	ledger    domain.StaffingReader
	queue     domain.QueuedWorkReader
	handler   http.Handler
}

func newTaskDaemon(t *testing.T) *taskDaemon {
	t.Helper()
	d := &taskDaemon{bodies: map[string]string{}, routes: map[string]func() (int, string){
		"GET /api/v1/projects/repo": func() (int, string) {
			return 200, `{"project":{"id":"repo","path":"/tmp/repo","config":{"worker":{"agent":"claude-code"},"orchestrator":{"agent":"claude-code"}}}}`
		},
		"POST /api/v1/agents/claude-code/probe": func() (int, string) {
			return 200, `{"agent":{"id":"claude-code","authStatus":"configured"},"supported":true,"installed":true}`
		},
		"GET /api/v1/agents/auth-plans": func() (int, string) {
			return 200, `{"plans":[{"agentId":"codex","displayCommand":"codex login"},{"agentId":"claude-code","displayCommand":"claude auth login"}]}`
		},
	}}
	cfg := setConfigEnv(t)
	d.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		body, _ := io.ReadAll(r.Body)
		d.mu.Lock()
		if key != cliInvokedRequest {
			d.requests = append(d.requests, key)
			d.bodies[key] = string(body)
		}
		d.lastQuery = r.URL.RawQuery
		d.allQueries = append(d.allQueries, r.URL.RawQuery)
		route, taskRoute := d.routes[key], d.taskRoute
		d.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if session, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/sessions/"), "/task"); ok && taskRoute && route == nil {
			serveTaskRoute(w, r, d.handler, session, d.ledger, d.queue)
			return
		}
		if route == nil {
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"error":"not_found","code":"NOT_FOUND","message":`+jsonQuote("no route "+key)+`}`)
			return
		}
		status, out := route()
		if status < 0 {
			// Simulate a reply lost after the request reached the daemon.
			if hj, ok := w.(http.Hijacker); ok {
				conn, _, _ := hj.Hijack()
				_ = conn.Close()
			}
			return
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, out)
	})
	srv := httptest.NewServer(d.handler)
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	return d
}

func (d *taskDaemon) set(key string, status int, body string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.routes[key] = func() (int, string) { return status, body }
}

func (d *taskDaemon) setFunc(key string, fn func() (int, string)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.routes[key] = fn
}

func (d *taskDaemon) queries() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.allQueries...)
}

func (d *taskDaemon) saw(key string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, r := range d.requests {
		if r == key {
			return true
		}
	}
	return false
}

// fakeClockDeps makes Sleep advance Now, so wait loops run instantly.
func fakeClockDeps() Deps {
	now := time.Unix(1_800_000_000, 0)
	var mu sync.Mutex
	return Deps{
		ProcessAlive: func(int) bool { return true },
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
		Sleep: func(d time.Duration) {
			mu.Lock()
			defer mu.Unlock()
			now = now.Add(d)
		},
	}
}

func decodeTaskResult(t *testing.T, out string) map[string]any {
	t.Helper()
	var res map[string]any
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out)
	}
	for _, want := range []string{"status", "taskId", "sessionIds", "reason", "fix"} {
		if _, ok := res[want]; !ok {
			t.Fatalf("JSON missing %q: %s", want, out)
		}
	}
	for k := range res {
		if !slices.Contains([]string{"status", "taskId", "sessionIds", "url", "reason", "fix", "agent", "model", "effort"}, k) {
			t.Fatalf("JSON has extra key %q: %s", k, out)
		}
	}
	return res
}

func TestTaskStartWorkerSignedOutFailsWithLoginCommand(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("POST /api/v1/orchestrators/delegate", 202, `{"ok":true,"workerId":"repo-1"}`)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"idle"}}}`)
	d.set("GET /api/v1/sessions/repo-1/conversation", 200, `{"turns":[{"id":"t1","state":"failed","failureCode":"auth_required","errorMessage":"Not logged in · Please run /login"}]}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--worker", "--wait", "--json")
	if got := ExitCode(err); got != 1 {
		t.Fatalf("exit = %d (%v), want 1", got, err)
	}
	res := decodeTaskResult(t, out)
	if res["status"] != "failed" || res["taskId"] != "repo-1" || res["fix"] != "run `claude auth login`, then retry" {
		t.Fatalf("result = %v", res)
	}
	if !strings.Contains(res["reason"].(string), "auth_required") {
		t.Fatalf("reason = %v", res["reason"])
	}
	if !reflect.DeepEqual(res["sessionIds"], []any{"repo-1"}) {
		t.Fatalf("sessionIds = %v", res["sessionIds"])
	}
	var req map[string]any
	_ = json.Unmarshal([]byte(d.bodies["POST /api/v1/orchestrators/delegate"]), &req)
	if req["projectId"] != "repo" || req["brief"] != "fix calc" {
		t.Fatalf("delegate body = %v", req)
	}
	if d.saw("POST /api/v1/orchestrators") {
		t.Fatal("--worker must not start the orchestrator")
	}
}

func TestTaskStartPreflightUnauthorizedStopsBeforeSpawning(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("POST /api/v1/agents/claude-code/probe", 200, `{"agent":{"id":"claude-code","authStatus":"unauthorized"},"supported":true,"installed":true}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--worker", "--json")
	if got := ExitCode(err); got != 1 {
		t.Fatalf("exit = %d (%v), want 1", got, err)
	}
	res := decodeTaskResult(t, out)
	if res["status"] != "failed" || res["fix"] != "run `claude auth login`, then retry" {
		t.Fatalf("result = %v", res)
	}
	if d.saw("POST /api/v1/orchestrators/delegate") {
		t.Fatal("a signed-out agent must not get a session")
	}
}

func TestTaskStartOrchestratorSignInConflictNamesLogin(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("POST /api/v1/orchestrators", 409, `{"error":"conflict","code":"AGENT_ACCOUNT_DEFAULT_UNUSABLE","message":"The default account is signed out"}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--json")
	if got := ExitCode(err); got != 1 {
		t.Fatalf("exit = %d (%v), want 1", got, err)
	}
	res := decodeTaskResult(t, out)
	if res["fix"] != "run `claude auth login`, then retry" || !strings.Contains(res["reason"].(string), "AGENT_ACCOUNT_DEFAULT_UNUSABLE") {
		t.Fatalf("result = %v", res)
	}
}

func TestTaskRefusedByTheTokenExitsFive(t *testing.T) {
	refused := `{"error":"forbidden","code":"GRANT_REFUSED","message":"this token is read; this needs operate"}`
	revoked := `{"error":"unauthorized","code":"AGENT_TOKEN_INVALID","message":"this agent token was revoked"}`
	chat := `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"idle"}}}`
	archived := `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"ready","isTerminated":true,"activity":{"state":"exited"}}}`
	terminal := `{"session":{"id":"repo-1","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"idle"}}}`
	orchestrator := map[string]string{
		"GET /api/v1/sessions/repo-orchestrator": `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"idle"}}}`,
		"GET /api/v1/sessions/repo-orchestrator/conversation": `{"turns":[{"id":"t2","state":"completed"}],"activities":[
			{"id":"a1","turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-3"}}]}`,
	}
	withWorker := func(worker string) map[string]string {
		routes := map[string]string{"GET /api/v1/sessions/repo-3": worker}
		for k, v := range orchestrator {
			routes[k] = v
		}
		return routes
	}
	start := []string{"task", "start", "fix calc", "--project", "repo", "--json"}
	dryRun := []string{"task", "start", "fix calc", "--project", "repo", "--dry-run"}
	status := []string{"task", "status", "repo-1", "--json"}
	wait := []string{"task", "wait", "repo-1", "--json"}
	folded := []string{"task", "status", "repo-orchestrator:t2", "--json"}
	for _, tc := range []struct {
		name        string
		ok          map[string]string
		route, body string
		args        []string
	}{
		{"start below the token level", nil, "POST /api/v1/agents/claude-code/probe", refused, start},
		{"start outside the token's projects", nil, "GET /api/v1/projects/repo", refused, start},
		{"orchestrator start refused", nil, "POST /api/v1/orchestrators", refused, start},
		{"start revoked before the orchestrator session read", map[string]string{"POST /api/v1/orchestrators": `{"orchestrator":{"id":"repo-1"}}`}, "GET /api/v1/sessions/repo-1", revoked, start},
		{"dry run outside the token's projects", nil, "GET /api/v1/projects/repo", refused, dryRun},
		{"dry run revoked before the access check", nil, "POST /api/v1/access/check", revoked, dryRun},
		{"status outside the token's projects", nil, "GET /api/v1/sessions/repo-1", refused, status},
		{"wait outside the token's projects", nil, "GET /api/v1/sessions/repo-1", refused, wait},
		{"status revoked before the conversation read", map[string]string{"GET /api/v1/sessions/repo-1": chat}, "GET /api/v1/sessions/repo-1/conversation", revoked, status},
		{"wait revoked before the conversation read", map[string]string{"GET /api/v1/sessions/repo-1": chat}, "GET /api/v1/sessions/repo-1/conversation", revoked, wait},
		{"status of an archived session revoked before the conversation read", map[string]string{"GET /api/v1/sessions/repo-1": archived}, "GET /api/v1/sessions/repo-1/conversation", revoked, status},
		{"status of a terminal session revoked before the history read", map[string]string{"GET /api/v1/sessions/repo-1": terminal}, "GET /api/v1/sessions/repo-1/history", revoked, status},
		{"status revoked before a worker read", orchestrator, "GET /api/v1/sessions/repo-3", revoked, folded},
		{"status revoked before a terminal worker's history read", withWorker(`{"session":{"id":"repo-3","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"exited"}}}`), "GET /api/v1/sessions/repo-3/history", revoked, folded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newTaskDaemon(t)
			for route, body := range tc.ok {
				d.set(route, http.StatusOK, body)
			}
			d.set(tc.route, http.StatusForbidden, tc.body)
			_, _, err := executeCLI(t, fakeClockDeps(), tc.args...)
			if got := ExitCode(err); got != exitRefused {
				t.Fatalf("exit = %d (%v), want %d", got, err, exitRefused)
			}
		})
	}
}

func TestTaskWaitRefusedFinalReadExitsFive(t *testing.T) {
	d := newTaskDaemon(t)
	deps := fakeClockDeps()
	start := deps.Now()
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.setFunc("GET /api/v1/sessions/repo-orchestrator/conversation", func() (int, string) {
		if deps.Now().Sub(start) < 10*time.Second {
			return 200, `{"turns":[{"id":"t1","state":"running"},{"id":"t2","state":"queued"}]}`
		}
		return http.StatusUnauthorized, `{"error":"unauthorized","code":"AGENT_TOKEN_INVALID","message":"this agent token was revoked"}`
	})

	_, _, err := executeCLI(t, deps, "task", "wait", "repo-orchestrator:t2", "--timeout", "10s", "--json")
	if got := ExitCode(err); got != exitRefused {
		t.Fatalf("exit = %d (%v), want %d", got, err, exitRefused)
	}
}

func TestTaskStartOrchestratorWaitsForTheTurnToRun(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("POST /api/v1/orchestrators", 201, `{"orchestrator":{"id":"repo-orchestrator","projectId":"repo"}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.set("POST /api/v1/sessions/repo-orchestrator/conversation/messages", 202, `{"turnId":"t2","state":"queued","duplicate":false}`)
	// The worker the turn started is busy too.
	d.set("GET /api/v1/sessions/repo-5", 200, `{"session":{"id":"repo-5","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.set("GET /api/v1/sessions/repo-5/conversation", 200, `{"turns":[{"id":"w1","state":"running"}]}`)
	deps := fakeClockDeps()
	polls := 0
	var firstRunning time.Time
	d.setFunc("GET /api/v1/sessions/repo-orchestrator/conversation", func() (int, string) {
		polls++
		if polls < 3 {
			return 200, `{"turns":[{"id":"t1","state":"running"},{"id":"t2","state":"queued"}]}`
		}
		if firstRunning.IsZero() {
			firstRunning = deps.Now()
		}
		return 200, `{"turns":[{"id":"t1","state":"completed"},{"id":"t2","state":"running"}],"activities":[
			{"turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-5"}}]}`
	})

	out, _, err := executeCLI(t, deps, "task", "start", "fix calc", "--project", "repo", "--wait", "--json")
	if err != nil {
		t.Fatalf("exit = %d: %v\n%s", ExitCode(err), err, out)
	}
	res := decodeTaskResult(t, out)
	if res["status"] != "running" || res["taskId"] != "repo-orchestrator:t2" {
		t.Fatalf("result = %v", res)
	}
	if !reflect.DeepEqual(res["sessionIds"], []any{"repo-orchestrator", "repo-5"}) {
		t.Fatalf("sessionIds = %v", res["sessionIds"])
	}
	// A running turn counts as started only after it has run for five seconds.
	if settled := deps.Now().Sub(firstRunning); settled < 5*time.Second {
		t.Fatalf("reported running %s after the turn was first seen running; want at least 5s", settled)
	}
	var msg map[string]string
	_ = json.Unmarshal([]byte(d.bodies["POST /api/v1/sessions/repo-orchestrator/conversation/messages"]), &msg)
	if msg["text"] != "fix calc" {
		t.Fatalf("message = %q; want the brief unchanged", msg["text"])
	}
	if msg["startedFrom"] != "command" {
		t.Fatalf("startedFrom = %q, want command", msg["startedFrom"])
	}
	if !strings.HasPrefix(msg["clientMessageId"], "ao-task-") {
		t.Fatalf("clientMessageId = %q", msg["clientMessageId"])
	}
}

func TestTaskStartOrchestratorTerminalFallsBackToSend(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("POST /api/v1/orchestrators", 201, `{"orchestrator":{"id":"repo-orchestrator","projectId":"repo"}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"active"}}}`)
	d.set("POST /api/v1/sessions/repo-orchestrator/conversation/messages", 409, `{"error":"conflict","code":"SESSION_MODE_MISMATCH","message":"no chat conversation"}`)
	d.set("POST /api/v1/sessions/repo-orchestrator/send", 200, `{"ok":true,"sessionId":"repo-orchestrator","message":"fix calc"}`)
	t.Setenv("AO_SESSION_ID", "") // outside any Orchestrator session

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo")
	if err != nil {
		t.Fatalf("exit = %d: %v", ExitCode(err), err)
	}
	// No recorded turns: session activity alone never confirms the brief.
	if !strings.HasPrefix(out, "task repo-orchestrator:tui-") || !strings.Contains(out, ": starting (the session is active, but no turn for this task is recorded (terminal session); "+
		"a task that arrived while the agent was busy is never recorded, so if this stays, look at the session before you send it again)") {
		t.Fatalf("stdout = %q", out)
	}
	var sent map[string]any
	_ = json.Unmarshal([]byte(d.bodies["POST /api/v1/sessions/repo-orchestrator/send"]), &sent)
	if !reflect.DeepEqual(sent, map[string]any{"message": "fix calc", "userAuthored": true}) {
		t.Fatalf("send body = %v; want what `ao send` sends outside a session", sent)
	}

	// Inside a session, the calling agent names itself instead.
	t.Setenv("AO_SESSION_ID", "other-7")
	if _, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo"); err != nil {
		t.Fatalf("inside a session: exit = %d: %v", ExitCode(err), err)
	}
	sent = nil
	d.mu.Lock()
	_ = json.Unmarshal([]byte(d.bodies["POST /api/v1/sessions/repo-orchestrator/send"]), &sent)
	d.mu.Unlock()
	if !reflect.DeepEqual(sent, map[string]any{"message": "[from other-7] fix calc", "senderSessionId": "other-7"}) {
		t.Fatalf("send body inside a session = %v", sent)
	}

	// The task id fingerprints the text that was delivered.
	out, _, err = executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--json")
	if err != nil {
		t.Fatalf("inside a session: exit = %d: %v", ExitCode(err), err)
	}
	delivered := canonicalBrief("[from other-7] fix calc")
	want := fmt.Sprintf("-%d-%s", len(delivered), briefHash(delivered))
	if id, _ := decodeTaskResult(t, out)["taskId"].(string); !strings.HasSuffix(id, want) {
		t.Fatalf("taskId = %q, want the fingerprint %q of the delivered text", id, want)
	}

	// A person typing in that session's terminal tab is still the person.
	t.Setenv("AO_SHELL_TERMINAL", "1")
	if _, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo"); err != nil {
		t.Fatalf("terminal tab: exit = %d: %v", ExitCode(err), err)
	}
	sent = nil
	d.mu.Lock()
	_ = json.Unmarshal([]byte(d.bodies["POST /api/v1/sessions/repo-orchestrator/send"]), &sent)
	d.mu.Unlock()
	if !reflect.DeepEqual(sent, map[string]any{"message": "fix calc", "userAuthored": true}) {
		t.Fatalf("send body from a terminal tab = %v", sent)
	}
	if d.saw("GET /api/v1/sessions/repo-orchestrator/conversation") {
		t.Fatal("a terminal session has no conversation to read")
	}
}

func chatOrchestratorDaemon(t *testing.T) *taskDaemon {
	t.Helper()
	d := newTaskDaemon(t)
	d.set("POST /api/v1/orchestrators", 201, `{"orchestrator":{"id":"repo-orchestrator","projectId":"repo"}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, `{"turns":[{"id":"t2","state":"running"}]}`)
	d.set("POST /api/v1/sessions/repo-orchestrator/conversation/messages", 202, `{"turnId":"t2","state":"queued","duplicate":false}`)
	return d
}

func sentGoal(t *testing.T, d *taskDaemon) (text string, automation bool) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	var msg struct {
		Text               string `json:"text"`
		AutomationAuthored bool   `json:"automationAuthored"`
	}
	if err := json.Unmarshal([]byte(d.bodies["POST /api/v1/sessions/repo-orchestrator/conversation/messages"]), &msg); err != nil {
		t.Fatalf("no goal was sent: %v", err)
	}
	return msg.Text, msg.AutomationAuthored
}

func TestTaskStartNamesASessionOnASavedHost(t *testing.T) {
	for _, tc := range []struct {
		name, shellTab, wantText string
		wantAutomation           bool
	}{
		{"a session", "", "[from repo-2 on " + testLocalHostID + "] fix calc", true},
		{"a person in its terminal tab", "1", "fix calc", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := chatOrchestratorDaemon(t)
			configureSavedHost(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v1/identity":
					writeSavedHostIdentity(t, w, r)
				case "/api/v1/coordination/capabilities":
					writeSavedHostCapabilities(t, w, r)
				default:
					requireSavedHostRequest(t, r)
					d.handler.ServeHTTP(w, r)
				}
			}))
			t.Setenv("AO_SESSION_ID", "repo-2")
			t.Setenv("AO_SHELL_TERMINAL", tc.shellTab)

			if _, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--host", testSavedHostLabel); err != nil {
				t.Fatalf("exit = %d: %v", ExitCode(err), err)
			}
			if text, automation := sentGoal(t, d); text != tc.wantText || automation != tc.wantAutomation {
				t.Fatalf("sent %q automation=%v, want %q automation=%v", text, automation, tc.wantText, tc.wantAutomation)
			}
		})
	}
}

func TestTaskStartNamesASessionOnAnAccountMachine(t *testing.T) {
	d := chatOrchestratorDaemon(t)
	d.set("GET /api/v1/coordination/capabilities", 200, `{"capabilities":["automation-authored"]}`)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/identity" {
			_, _ = io.WriteString(w, `{"hostId":"h_b","apiVersion":1}`)
			return
		}
		d.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(remote.Close)
	f := &linkFixture{listed: `[{"hostId":"h_b","label":"box","url":"` + remote.URL + `","token":"tok"}]`}
	f.start(t)
	f.signIn(t, accountHost{HostID: "h_b", Label: "box", URL: remote.URL, Token: "tok"})
	clearCallerEnv(t)
	t.Setenv("AO_SESSION_ID", "repo-2")

	if _, err := f.exec(t, "task", "start", "fix calc", "--project", "repo", "--host", "box"); err != nil {
		t.Fatalf("exit = %d: %v", ExitCode(err), err)
	}
	if text, automation := sentGoal(t, d); !regexp.MustCompile(`^\[via repo-2 on [^\]]+\] fix calc$`).MatchString(text) || !automation {
		t.Fatalf("sent %q automation=%v, want the sender `ao send` names, as automation", text, automation)
	}
}

func TestTaskStartStopsBeforeStartingAnythingOnAMachineThatCannotNameTheSession(t *testing.T) {
	d := chatOrchestratorDaemon(t)
	configureSavedHost(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/identity":
			writeSavedHostIdentity(t, w, r)
		case "/api/v1/coordination/capabilities":
			_, _ = io.WriteString(w, `{"capabilities":[]}`)
		default:
			d.handler.ServeHTTP(w, r)
		}
	}))
	t.Setenv("AO_SESSION_ID", "repo-2")

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--host", testSavedHostLabel, "--json")
	if err == nil {
		t.Fatalf("exit = 0, want a refusal\n%s", out)
	}
	if reason, _ := decodeTaskResult(t, out)["reason"].(string); !strings.Contains(reason, "automation-authored") {
		t.Fatalf("reason = %q", reason)
	}
	if d.saw("POST /api/v1/orchestrators") {
		t.Fatal("an orchestrator was started on a machine that cannot name the sender")
	}
}

func TestTaskStartTerminalGoalOnAnAccountMachineCanBeConfirmed(t *testing.T) {
	d := chatOrchestratorDaemon(t)
	d.set("GET /api/v1/coordination/capabilities", 200, `{"capabilities":["automation-authored"]}`)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"idle"}}}`)
	d.set("POST /api/v1/sessions/repo-orchestrator/conversation/messages", 409, `{"error":"conflict","code":"SESSION_MODE_MISMATCH","message":"no chat conversation"}`)
	d.set("POST /api/v1/sessions/repo-orchestrator/send", 200, `{"ok":true,"sessionId":"repo-orchestrator"}`)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/identity" {
			_, _ = io.WriteString(w, `{"hostId":"h_b","apiVersion":1}`)
			return
		}
		d.handler.ServeHTTP(w, r)
	}))
	t.Cleanup(remote.Close)
	f := &linkFixture{listed: `[{"hostId":"h_b","label":"box","url":"` + remote.URL + `","token":"tok"}]`}
	f.start(t)
	f.signIn(t, accountHost{HostID: "h_b", Label: "box", URL: remote.URL, Token: "tok"})
	clearCallerEnv(t)
	t.Setenv("AO_SESSION_ID", "repo-2")

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--host", "box", "--json")
	if err != nil {
		t.Fatalf("exit = %d: %v\n%s", ExitCode(err), err, out)
	}
	var sent sendAPIRequest
	d.mu.Lock()
	_ = json.Unmarshal([]byte(d.bodies["POST /api/v1/sessions/repo-orchestrator/send"]), &sent)
	d.mu.Unlock()
	if !strings.HasPrefix(sent.Message, "[via repo-2 on ") || !strings.HasSuffix(sent.Message, "] fix calc") || sent.UserAuthored || !sent.AutomationAuthored {
		t.Fatalf("send body = %+v", sent)
	}

	payload, _ := json.Marshal(map[string]string{"prompt": domain.WrapSessionDelivery("session-send:1", sent.Message)})
	recorded := hookConversationFacts(domain.HarnessClaudeCode, "user-prompt-submit", payload).TurnUserRequest
	turns, _ := json.Marshal(map[string]any{"total": 1, "turns": []map[string]string{{"userRequest": recorded, "agentResponse": "fixed", "at": "2030-01-01T00:00:00Z"}}})
	d.set("GET /api/v1/sessions/repo-orchestrator/history", 200, string(turns))
	id, _ := decodeTaskResult(t, out)["taskId"].(string)
	out, _, err = executeCLI(t, fakeClockDeps(), "task", "wait", id, "--host", "box", "--json")
	if err != nil {
		t.Fatalf("wait: exit = %d: %v\n%s", ExitCode(err), err, out)
	}
	if res := decodeTaskResult(t, out); res["status"] != "done" {
		t.Fatalf("result = %v", res)
	}
}

func TestTaskWaitNeedsInputExitsThree(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-3", 200, `{"session":{"id":"repo-3","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	d.set("GET /api/v1/sessions/repo-3/conversation", 200, `{"turns":[{"id":"t1","state":"running"}],"activities":[{"turnId":"t1","activityKind":"approval","status":"pending"}]}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-3", "--json")
	if got := ExitCode(err); got != 3 {
		t.Fatalf("exit = %d (%v), want 3", got, err)
	}
	if res := decodeTaskResult(t, out); res["status"] != "needs_input" {
		t.Fatalf("result = %v", res)
	}
}

func TestTaskWaitTimesOutWithSignInHint(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"idle"}}}`)
	d.set("GET /api/v1/sessions/repo-1/conversation", 200, `{"turns":[]}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-1", "--timeout", "30s", "--json")
	// Submitted but never confirmed: exit 4, never a retry.
	if got := ExitCode(err); got != 4 {
		t.Fatalf("exit = %d (%v), want 4", got, err)
	}
	res := decodeTaskResult(t, out)
	if res["status"] != "starting" || !strings.Contains(res["reason"].(string), "timed out after 30s") || !strings.Contains(res["reason"].(string), "do not start it again") {
		t.Fatalf("result = %v", res)
	}
	if fix := res["fix"].(string); !strings.HasPrefix(fix, "follow it with `ao task wait repo-1`") || !strings.Contains(fix, "run `claude auth login` first") || strings.Contains(fix, "retry") {
		t.Fatalf("fix = %v", res["fix"])
	}
}

func TestTaskStatusDoneHumanOutput(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	d.set("GET /api/v1/sessions/repo-1/conversation", 200, `{"turns":[{"id":"t1","state":"completed"}]}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-1")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	want := "task repo-1: done (the agent finished its turn)\n  sessions: repo-1\n"
	if out != want {
		t.Fatalf("stdout = %q, want %q", out, want)
	}
}

func TestTaskStatusUnknownSessionFails(t *testing.T) {
	newTaskDaemon(t)
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-9", "--json")
	if got := ExitCode(err); got != 1 {
		t.Fatalf("exit = %d (%v), want 1", got, err)
	}
	// The daemon's envelope (message and code) is kept after the summary.
	if res := decodeTaskResult(t, out); !strings.HasPrefix(res["reason"].(string), "session repo-9 not found: ") || !strings.Contains(res["reason"].(string), "(NOT_FOUND)") {
		t.Fatalf("result = %v", res)
	}
}

func TestTaskStartResolvesProjectFromWorkingDirectory(t *testing.T) {
	d := newTaskDaemon(t)
	dir := t.TempDir()
	t.Chdir(dir)
	d.set("GET /api/v1/projects", 200, `{"projects":[{"id":"repo"}]}`)
	d.set("GET /api/v1/projects/repo", 200, `{"project":{"id":"repo","path":`+jsonQuote(dir)+`,"config":{"worker":{"agent":"claude-code"}}}}`)
	d.set("POST /api/v1/orchestrators/delegate", 202, `{"ok":true,"workerId":"repo-1"}`)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"provisioning"}}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--worker", "--json")
	if err != nil {
		t.Fatalf("exit = %d: %v", ExitCode(err), err)
	}
	if res := decodeTaskResult(t, out); res["status"] != "starting" || res["taskId"] != "repo-1" {
		t.Fatalf("result = %v", res)
	}
}

func TestTaskStartRejectsEmptyBrief(t *testing.T) {
	_, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "   ")
	if got := ExitCode(err); got != 2 {
		t.Fatalf("exit = %d (%v), want 2", got, err)
	}
}

func TestTaskExitErrorCarriesItsCode(t *testing.T) {
	if got := ExitCode(taskExitError{code: taskExitNeedsInput, msg: "waiting"}); got != 3 {
		t.Fatalf("ExitCode(needs input) = %d, want 3", got)
	}
	if got := ExitCode(taskExitError{code: 1, msg: "failed"}); got != 1 {
		t.Fatalf("ExitCode(failed) = %d", got)
	}
}

func TestTaskWaitRestartsSettleWhenARetryTakesOver(t *testing.T) {
	d := newTaskDaemon(t)
	deps := fakeClockDeps()
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	start := deps.Now()
	var retrySeen time.Time
	d.setFunc("GET /api/v1/sessions/repo-1/conversation", func() (int, string) {
		if deps.Now().Sub(start) < 4*time.Second {
			return 200, `{"turns":[{"id":"t1","state":"running"}]}`
		}
		if retrySeen.IsZero() {
			retrySeen = deps.Now()
		}
		return 200, `{"turns":[{"id":"t1","state":"failed"},{"id":"t2","state":"running","retryOfTurnId":"t1"}]}`
	})

	out, _, err := executeCLI(t, deps, "task", "wait", "repo-1", "--json")
	if err != nil {
		t.Fatalf("exit = %d: %v", ExitCode(err), err)
	}
	if res := decodeTaskResult(t, out); res["status"] != "running" {
		t.Fatalf("result = %v", res)
	}
	if retrySeen.IsZero() {
		t.Fatal("wait returned before it ever saw the retry t2")
	}
	if settled := deps.Now().Sub(retrySeen); settled < 5*time.Second {
		t.Fatalf("retry reported started after %s; the settle time must restart for the new turn", settled)
	}
}

func TestTaskWaitDeadlineBeforeSettleIsATimeout(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.set("GET /api/v1/sessions/repo-1/conversation", 200, `{"turns":[{"id":"t1","state":"running"}]}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-1", "--timeout", "2s", "--json")
	if got := ExitCode(err); got != 4 {
		t.Fatalf("exit = %d (%v), want 4", got, err)
	}
	if res := decodeTaskResult(t, out); res["status"] != "running" || !strings.Contains(res["reason"].(string), "only just started") {
		t.Fatalf("result = %v", res)
	}
}

func TestTaskStatusKeepsARefusalOnAnOlderPage(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.setFunc("GET /api/v1/sessions/repo-1/conversation", func() (int, string) {
		d.mu.Lock()
		query := d.lastQuery
		d.mu.Unlock()
		if query == "beforeSequence=300" {
			return http.StatusUnauthorized, `{"error":"unauthorized","code":"AGENT_TOKEN_INVALID","message":"this agent token was revoked"}`
		}
		return 200, `{"hasMoreBefore":true,"oldestSequence":300,"turns":[{"id":"t9","state":"running"}]}`
	})

	_, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-1", "--json")
	if got := ExitCode(err); got != exitRefused {
		t.Fatalf("exit = %d (%v), want %d", got, err, exitRefused)
	}
}

func TestTaskStatusPagesBackToTheFirstTurn(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.setFunc("GET /api/v1/sessions/repo-1/conversation", func() (int, string) {
		d.mu.Lock()
		query := d.lastQuery
		d.mu.Unlock()
		if query == "beforeSequence=300" {
			return 200, `{"hasMoreBefore":false,"oldestSequence":1,"turns":[{"id":"t1","state":"failed","failureCode":"auth_required","errorMessage":"Not logged in"}]}`
		}
		return 200, `{"hasMoreBefore":true,"oldestSequence":300,"turns":[{"id":"t9","state":"running"}]}`
	})

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-1", "--json")
	if got := ExitCode(err); got != 1 {
		t.Fatalf("exit = %d (%v), want 1", got, err)
	}
	if res := decodeTaskResult(t, out); res["status"] != "failed" || res["fix"] != "run `claude auth login`, then retry" {
		t.Fatalf("result = %v", res)
	}
}

func TestTaskStartAmbiguousProjectIsAUsageError(t *testing.T) {
	d := newTaskDaemon(t)
	dir := t.TempDir()
	t.Chdir(dir)
	d.set("GET /api/v1/projects", 200, `{"projects":[{"id":"a"},{"id":"b"}]}`)
	d.set("GET /api/v1/projects/a", 200, `{"project":{"id":"a","path":`+jsonQuote(dir)+`}}`)
	d.set("GET /api/v1/projects/b", 200, `{"project":{"id":"b","path":`+jsonQuote(dir)+`}}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--json")
	if got := ExitCode(err); got != 2 {
		t.Fatalf("exit = %d (%v), want 2", got, err)
	}
	if out != "" {
		t.Fatalf("a usage error prints no JSON, got %q", out)
	}
}

func TestTaskStartRetriesALostReplyWithTheSameMessageID(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("POST /api/v1/orchestrators", 201, `{"orchestrator":{"id":"repo-orchestrator","projectId":"repo"}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, `{"turns":[{"id":"t2","state":"running"}]}`)
	var ids []string
	d.setFunc("POST /api/v1/sessions/repo-orchestrator/conversation/messages", func() (int, string) {
		var msg map[string]string
		d.mu.Lock()
		_ = json.Unmarshal([]byte(d.bodies["POST /api/v1/sessions/repo-orchestrator/conversation/messages"]), &msg)
		ids = append(ids, msg["clientMessageId"])
		n := len(ids)
		d.mu.Unlock()
		if n == 1 {
			return -1, "" // drop the connection
		}
		return 202, `{"turnId":"t2","state":"running","duplicate":true}`
	})

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--json")
	if err != nil {
		t.Fatalf("exit = %d: %v", ExitCode(err), err)
	}
	if res := decodeTaskResult(t, out); res["taskId"] != "repo-orchestrator:t2" {
		t.Fatalf("result = %v", res)
	}
	d.mu.Lock()
	got := append([]string(nil), ids...)
	d.mu.Unlock()
	if len(got) != 2 || got[0] != got[1] || got[0] == "" {
		t.Fatalf("client message ids = %v; want the retry to reuse the first id", got)
	}
}

func TestTaskStartRequestIDNamesTheSameGoalAgain(t *testing.T) {
	d := chatOrchestratorDaemon(t)
	d.set("GET /api/v1/sessions", 200, `{"sessions":[]}`)
	var ids []string
	d.setFunc("POST /api/v1/sessions/repo-orchestrator/conversation/messages", func() (int, string) {
		text, _ := sentBody(t, d, "POST /api/v1/sessions/repo-orchestrator/conversation/messages")["clientMessageId"].(string)
		ids = append(ids, text)
		return 202, `{"turnId":"t2","duplicate":true}`
	})
	for range 2 {
		out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--request-id", "g1", "--json")
		if err != nil {
			t.Fatalf("exit = %d: %v", ExitCode(err), err)
		}
		if res := decodeTaskResult(t, out); res["taskId"] != "repo-orchestrator:t2" {
			t.Fatalf("result = %v", res)
		}
	}
	if !slices.Equal(ids, []string{"ao-task-g1", "ao-task-g1"}) {
		t.Fatalf("client message ids = %v", ids)
	}
}

func TestTaskStartLostReplyNamesTheIDThatMakesARepeatSafe(t *testing.T) {
	for _, tc := range []struct {
		name, route, field, reply string
		args                      []string
	}{
		{"orchestrator, own id", "POST /api/v1/sessions/repo-orchestrator/conversation/messages", "clientMessageId", `{"turnId":"t2"}`, nil},
		{"orchestrator, given id", "POST /api/v1/sessions/repo-orchestrator/conversation/messages", "clientMessageId", `{"turnId":"t2"}`, []string{"--request-id", "my goal"}},
		{"worker, own id", "POST /api/v1/orchestrators/delegate", "clientRequestId", `{"ok":true,"workerId":"repo-1"}`, []string{"--worker"}},
		{"worker, given id", "POST /api/v1/orchestrators/delegate", "clientRequestId", `{"ok":true,"workerId":"repo-1"}`, []string{"--worker", "--request-id", "g1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := chatOrchestratorDaemon(t)
			d.set("GET /api/v1/sessions", 200, `{"sessions":[]}`)
			// The handler of a cut connection is not ordered before the test
			// goroutine, so what they share is synchronized.
			var lost atomic.Bool
			lost.Store(true)
			ids := make(chan string, 8)
			d.setFunc(tc.route, func() (int, string) {
				id, _ := sentBody(t, d, tc.route)[tc.field].(string)
				ids <- id
				if lost.Load() {
					return -1, ""
				}
				return 202, tc.reply
			})
			args := append([]string{"task", "start", "fix calc", "--project", "repo", "--json"}, tc.args...)

			out, _, _ := executeCLI(t, fakeClockDeps(), args...)
			res := decodeTaskResult(t, out)
			advised := regexp.MustCompile("`--request-id '([^']+)'`").FindStringSubmatch(res["fix"].(string))
			if advised == nil || strings.Contains(res["reason"].(string), "ao-task-") {
				t.Fatalf("result = %v; want the fix to name the --request-id", res)
			}

			lost.Store(false)
			_, _, _ = executeCLI(t, fakeClockDeps(), append(args, "--request-id", advised[1])...)
			var sent []string
			for len(ids) > 0 {
				sent = append(sent, <-ids)
			}
			if len(sent) != 3 || sent[0] != sent[1] || sent[0] != sent[2] {
				t.Fatalf("ids sent = %v; want the advised repeat to reuse the first id", sent)
			}
		})
	}
}

func TestTaskStartWorkerRequestIDIsTheSessionStartsRequestID(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("POST /api/v1/orchestrators/delegate", 202, `{"ok":true,"workerId":"repo-1"}`)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"tui","provisionState":"provisioning"}}`)

	if _, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--worker", "--request-id", "g1"); err != nil {
		t.Fatalf("exit = %d: %v", ExitCode(err), err)
	}
	if got := sentBody(t, d, "POST /api/v1/orchestrators/delegate")["clientRequestId"]; got != "ao-task-g1" {
		t.Fatalf("clientRequestId = %v", got)
	}
}

func TestTaskStartRequestIDRefusesARunningTerminalOrchestrator(t *testing.T) {
	d := chatOrchestratorDaemon(t)
	d.set("GET /api/v1/sessions", 200, `{"sessions":[{"id":"repo-orchestrator","projectId":"repo","mode":"tui"}]}`)

	_, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--request-id", "g1")
	if ExitCode(err) != 2 || !strings.Contains(err.Error(), "repo-orchestrator runs in a terminal") {
		t.Fatalf("exit = %d (%v), want 2 naming the terminal", ExitCode(err), err)
	}
	if slices.ContainsFunc(d.requests, func(r string) bool { return strings.HasPrefix(r, "POST ") }) {
		t.Fatalf("requests = %v; want nothing started or sent", d.requests)
	}
	if !slices.Contains(d.queries(), "active=true&orchestratorOnly=true&project=repo") {
		t.Fatalf("queries = %v", d.queries())
	}
}

func TestTaskStatusStaysWithTheAskedOrchestratorWhenTheNewestLacksTheGoal(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-old", 200, `{"session":{"id":"repo-old","projectId":"repo","kind":"orchestrator","mode":"chat","isTerminated":true,"provisionState":"ready","activity":{"state":"exited"}}}`)
	d.set("GET /api/v1/sessions/repo-old/conversation", 200, `{"turns":[]}`)
	d.set("GET /api/v1/sessions", 200, `{"sessions":[{"id":"repo-new","projectId":"repo","kind":"orchestrator","mode":"chat","createdAt":"2027-01-02T00:00:00Z"}]}`)
	d.set("GET /api/v1/sessions/repo-new/conversation", 200, `{"turns":[{"id":"t9","state":"completed"}]}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-old:t1", "--json")
	res := decodeTaskResult(t, out)
	if ExitCode(err) != 1 || !reflect.DeepEqual(res["sessionIds"], []any{"repo-old"}) || strings.Contains(res["reason"].(string), "repo-new") {
		t.Fatalf("exit = %d, result = %v", ExitCode(err), res)
	}
}

func TestTaskTerminalUnrecordedReasonNamesItsCause(t *testing.T) {
	const (
		quoting = `explain <ao-session-delivery id="x"> and </ao-session-delivery>`
		busy    = "a task that arrived while the agent was busy is never recorded"
		tags    = "holds both the opening and closing tag of a session delivery"
	)
	for name, tc := range map[string]struct {
		caller, brief string
		extra         []string
		status        bool
		named, unsaid []string
	}{
		"a session's quoting brief":            {"other-7", quoting, nil, false, []string{tags}, []string{"busy"}},
		"a session's quoting brief, waited on": {"other-7", quoting, []string{"--wait"}, false, []string{tags}, []string{"busy"}},
		"a session's plain brief":              {"other-7", "fix calc", nil, false, []string{busy}, []string{"tag"}},
		"a person's quoting brief is recorded": {"", quoting, nil, false, []string{busy}, []string{"tag"}},
		"a status read without the brief":      {"other-7", quoting, nil, true, []string{"busy", tags}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			d := chatOrchestratorDaemon(t)
			d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"active"}}}`)
			d.set("POST /api/v1/sessions/repo-orchestrator/conversation/messages", 409, `{"error":"conflict","code":"SESSION_MODE_MISMATCH","message":"no chat conversation"}`)
			d.set("POST /api/v1/sessions/repo-orchestrator/send", 200, `{"ok":true}`)
			t.Setenv("AO_SESSION_ID", tc.caller)

			args := append([]string{"task", "start", tc.brief, "--project", "repo", "--json"}, tc.extra...)
			out, _, _ := executeCLI(t, fakeClockDeps(), args...)
			res := decodeTaskResult(t, out)
			if tc.status {
				out, _, _ = executeCLI(t, fakeClockDeps(), "task", "status", res["taskId"].(string), "--json")
				res = decodeTaskResult(t, out)
			}
			reason, _ := res["reason"].(string)
			for _, part := range tc.named {
				if !strings.Contains(reason, part) {
					t.Errorf("reason %q, want it to name %q", reason, part)
				}
			}
			for _, part := range tc.unsaid {
				if strings.Contains(reason, part) {
					t.Errorf("reason %q, want no %q", reason, part)
				}
			}
			if !strings.Contains(reason, "look at the session") {
				t.Errorf("reason %q, want it to say where to look", reason)
			}
		})
	}
}

func TestTaskStartRequestIDNeverFallsBackToTheTerminal(t *testing.T) {
	for _, tc := range []struct{ name, running, want string }{
		{"a new one is a terminal", `[]`, "repo-orchestrator was started and runs in a terminal; the task was not sent"},
		{"it became one after the check", `[{"id":"repo-orchestrator","projectId":"repo","mode":"chat"}]`, "and repo-orchestrator runs in a terminal; the task was not sent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := chatOrchestratorDaemon(t)
			d.set("GET /api/v1/sessions", 200, `{"sessions":`+tc.running+`}`)
			d.set("POST /api/v1/sessions/repo-orchestrator/conversation/messages", 409, `{"error":"conflict","code":"SESSION_MODE_MISMATCH","message":"no chat conversation"}`)

			_, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--request-id", "g1")
			if ExitCode(err) != 2 || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("exit = %d (%v), want 2 with %q", ExitCode(err), err, tc.want)
			}
			if !d.saw("POST /api/v1/orchestrators") || d.saw("POST /api/v1/sessions/repo-orchestrator/send") {
				t.Fatalf("requests = %v; want the orchestrator asked for and nothing typed into it", d.requests)
			}
		})
	}
}

func TestTaskStartRequestIDIgnoresTheProjectsTerminalPin(t *testing.T) {
	d := chatOrchestratorDaemon(t)
	d.set("GET /api/v1/projects/repo", 200, `{"project":{"id":"repo","config":{"sessionInterface":"tui","orchestrator":{"agent":"claude-code"}}}}`)
	d.set("GET /api/v1/sessions", 200, `{"sessions":[{"id":"repo-orchestrator","projectId":"repo","mode":"chat"}]}`)

	if _, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--request-id", "g1"); err != nil {
		t.Fatalf("exit = %d: %v", ExitCode(err), err)
	}
	if !d.saw("POST /api/v1/sessions/repo-orchestrator/conversation/messages") {
		t.Fatalf("requests = %v; want the goal sent", d.requests)
	}
}

func sentBody(t *testing.T, d *taskDaemon, key string) map[string]any {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	var body map[string]any
	if err := json.Unmarshal([]byte(d.bodies[key]), &body); err != nil {
		t.Errorf("no body for %s: %v", key, err)
	}
	return body
}

func TestTaskStartUnconfirmedDeliveryHasNoTaskID(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("POST /api/v1/orchestrators", 201, `{"orchestrator":{"id":"repo-orchestrator","projectId":"repo"}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.set("POST /api/v1/sessions/repo-orchestrator/conversation/messages", -1, "")

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--json")
	if got := ExitCode(err); got != 1 {
		t.Fatalf("exit = %d (%v), want 1", got, err)
	}
	res := decodeTaskResult(t, out)
	if res["taskId"] != "" || !strings.Contains(res["reason"].(string), "could not confirm that orchestrator repo-orchestrator received the task") ||
		!strings.Contains(res["fix"].(string), "run the same command again with `--request-id ") {
		t.Fatalf("result = %v", res)
	}
}

func TestExitCodeKeepsOtherExitErrorsAtOne(t *testing.T) {
	// Re-run this test binary as a helper that exits 2, so the check needs no
	// POSIX shell (the native E2E job also runs on Windows).
	if os.Getenv("AO_TASK_TEST_EXIT_HELPER") == "1" {
		os.Exit(2)
	}
	helper := exec.Command(os.Args[0], "-test.run=^TestExitCodeKeepsOtherExitErrorsAtOne$")
	helper.Env = append(os.Environ(), "AO_TASK_TEST_EXIT_HELPER=1")
	err := helper.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
		t.Fatalf("setup: %v", err)
	}
	if got := ExitCode(fmt.Errorf("codex login failed: %w", err)); got != 1 {
		t.Fatalf("ExitCode(wrapped exec.ExitError) = %d, want 1", got)
	}
}

func TestTaskStatusPagesBackWhileThePageSplitsTheTurn(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-7", 200, `{"session":{"id":"repo-7","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	d.set("GET /api/v1/sessions/repo-7/conversation", 200, `{"turns":[{"id":"w1","state":"completed"}]}`)
	var pages []string
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.setFunc("GET /api/v1/sessions/repo-orchestrator/conversation", func() (int, string) {
		d.mu.Lock()
		query := d.lastQuery
		d.mu.Unlock()
		pages = append(pages, query)
		switch query {
		case "beforeSequence=300":
			// Older rows of the same turn, including the worker it spawned.
			return 200, `{"hasMoreBefore":true,"oldestSequence":100,"turns":[{"id":"t2","state":"running"}],"activities":[
				{"id":"a1","turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-7"}}]}`
		case "beforeSequence=100":
			return 200, `{"hasMoreBefore":true,"oldestSequence":40,"turns":[{"id":"t1","state":"completed"}]}`
		case "":
			return 200, `{"hasMoreBefore":true,"oldestSequence":300,"turns":[{"id":"t2","state":"running"}]}`
		}
		t.Errorf("unexpected page %q", query)
		return 500, `{}`
	})

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orchestrator:t2", "--json")
	if err != nil {
		t.Fatalf("exit = %d: %v", ExitCode(err), err)
	}
	if res := decodeTaskResult(t, out); !reflect.DeepEqual(res["sessionIds"], []any{"repo-orchestrator", "repo-7"}) {
		t.Fatalf("result = %v", res)
	}
	if want := []string{"", "beforeSequence=300", "beforeSequence=100"}; !reflect.DeepEqual(pages, want) {
		t.Fatalf("pages read = %q; want %q (stop once the earlier turn t1 is loaded)", pages, want)
	}
}

func TestTaskStartWithNoRegisteredProjectIsAUsageError(t *testing.T) {
	d := newTaskDaemon(t)
	t.Chdir(t.TempDir())
	d.set("GET /api/v1/projects", 200, `{"projects":[]}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--json")
	if got := ExitCode(err); got != 2 {
		t.Fatalf("exit = %d (%v), want 2", got, err)
	}
	if out != "" || !strings.Contains(err.Error(), "ao project add --path <repo>") {
		t.Fatalf("stdout = %q, err = %v", out, err)
	}
}

func TestTaskWaitTimeoutWhileProvisioningDoesNotBlameSignIn(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"provisioning"}}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-1", "--timeout", "10s", "--json")
	if got := ExitCode(err); got != 4 {
		t.Fatalf("exit = %d (%v), want 4", got, err)
	}
	res := decodeTaskResult(t, out)
	if fix := res["fix"].(string); strings.Contains(fix, "signed in") || !strings.Contains(res["reason"].(string), "workspace setup had not finished") {
		t.Fatalf("result = %v", res)
	}
}

// Work then the prompt is reported as started, never done: the work may predate
// the brief, and a terminal session cannot confirm completion.
func TestTaskWaitTerminalWorkThenPromptIsStartedNotDone(t *testing.T) {
	d := newTaskDaemon(t)
	deps := fakeClockDeps()
	start := deps.Now()
	d.setFunc("GET /api/v1/sessions/repo-orchestrator", func() (int, string) {
		state := "waiting_input"
		if elapsed := deps.Now().Sub(start); elapsed >= time.Second && elapsed < 3*time.Second {
			state = "active"
		}
		return 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"` + state + `"}}}`
	})

	out, _, err := executeCLI(t, deps, "task", "wait", "repo-orchestrator", "--json")
	if err != nil {
		t.Fatalf("exit = %d: %v", ExitCode(err), err)
	}
	if res := decodeTaskResult(t, out); res["status"] != "running" || !strings.Contains(res["reason"].(string), "does not report whether this task is done") {
		t.Fatalf("result = %v", res)
	}
}

func TestTaskWaitTerminalPromptOnlySaysSoOnTimeout(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"waiting_input"}}}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-orchestrator", "--timeout", "10s", "--json")
	if got := ExitCode(err); got != 4 {
		t.Fatalf("exit = %d (%v), want 4", got, err)
	}
	res := decodeTaskResult(t, out)
	if !strings.Contains(res["reason"].(string), "the terminal session has not shown the task yet") || strings.Contains(res["fix"].(string), "signed in") {
		t.Fatalf("result = %v", res)
	}
}

func TestTaskStartWorkerRetriesALostReplyWithTheSameRequestID(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"provisioning"}}`)
	var ids []string
	d.setFunc("POST /api/v1/orchestrators/delegate", func() (int, string) {
		var req map[string]string
		d.mu.Lock()
		_ = json.Unmarshal([]byte(d.bodies["POST /api/v1/orchestrators/delegate"]), &req)
		ids = append(ids, req["clientRequestId"])
		n := len(ids)
		d.mu.Unlock()
		if n == 1 {
			return -1, ""
		}
		return 202, `{"ok":true,"workerId":"repo-1"}`
	})

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--worker", "--json")
	if err != nil {
		t.Fatalf("exit = %d: %v", ExitCode(err), err)
	}
	if res := decodeTaskResult(t, out); res["taskId"] != "repo-1" {
		t.Fatalf("result = %v", res)
	}
	d.mu.Lock()
	got := append([]string(nil), ids...)
	d.mu.Unlock()
	if len(got) != 2 || got[0] != got[1] || !strings.HasPrefix(got[0], "ao-task-") {
		t.Fatalf("client request ids = %v; want the retry to reuse the first id", got)
	}
}

func TestTaskStartTerminalDeliveryUnconfirmedPointsAtTheTerminal(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("POST /api/v1/orchestrators", 201, `{"orchestrator":{"id":"repo-1","projectId":"repo"}}`)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","url":"https://orchestrator.inc/open/session/repo/repo-1","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"idle"}}}`)
	d.set("POST /api/v1/sessions/repo-1/conversation/messages", 409, `{"error":"conflict","code":"SESSION_MODE_MISMATCH","message":"no chat conversation"}`)
	d.set("POST /api/v1/sessions/repo-1/send", 409, `{"error":"conflict","code":"SESSION_DELIVERY_UNCONFIRMED","message":"Message was written to the terminal but the agent did not start a turn"}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--json")
	// Typed but unsubmitted: delivered, not confirmed, so exit 4 and no resend.
	if got := ExitCode(err); got != 4 {
		t.Fatalf("exit = %d (%v), want 4", got, err)
	}
	res := decodeTaskResult(t, out)
	if !strings.HasPrefix(res["taskId"].(string), "repo-1:tui-") || !strings.Contains(res["reason"].(string), "do not start the task again") ||
		!strings.Contains(res["fix"].(string), "submit the brief waiting in its terminal") || !strings.Contains(res["fix"].(string), "run `claude auth login` first") ||
		res["url"] != "https://orchestrator.inc/open/session/repo/repo-1" {
		t.Fatalf("result = %v", res)
	}
	if want := map[string]any{"value": "claude-code", "source": ""}; !reflect.DeepEqual(res["agent"], want) || res["model"] == nil || res["effort"] == nil {
		t.Fatalf("agent, model and effort = %v, %v, %v; want agent %v and model and effort present", res["agent"], res["model"], res["effort"], want)
	}

	// With --wait the same instructions come back at once: a wait would only
	// replace them, and waiting does not submit the brief.
	out, _, err = executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--wait", "--json")
	if got := ExitCode(err); got != 4 {
		t.Fatalf("--wait: exit = %d (%v), want 4", got, err)
	}
	if res := decodeTaskResult(t, out); !strings.Contains(res["fix"].(string), "submit the brief waiting in its terminal") {
		t.Fatalf("--wait: result = %v", res)
	}
}

// A lost reply on the terminal /send keeps the timestamped task id and says
// not to resend: the brief may have been delivered.
func TestTaskStartTerminalSendLostReplyKeepsTheTaskID(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("POST /api/v1/orchestrators", 201, `{"orchestrator":{"id":"repo-1","projectId":"repo"}}`)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","url":"https://orchestrator.inc/open/session/repo/repo-1","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"idle"}}}`)
	d.set("POST /api/v1/sessions/repo-1/conversation/messages", 409, `{"error":"conflict","code":"SESSION_MODE_MISMATCH","message":"no chat conversation"}`)
	var sendMu sync.Mutex
	sends := 0
	d.setFunc("POST /api/v1/sessions/repo-1/send", func() (int, string) {
		sendMu.Lock()
		sends++
		sendMu.Unlock()
		return -1, "" // reply lost
	})

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--wait", "--json")
	if got := ExitCode(err); got != 4 {
		t.Fatalf("exit = %d (%v), want 4", got, err)
	}
	res := decodeTaskResult(t, out)
	if !strings.HasPrefix(res["taskId"].(string), "repo-1:tui-") || !strings.Contains(res["reason"].(string), "do not start it again") || !strings.Contains(res["fix"].(string), "ao session history repo-1") ||
		res["url"] != "https://orchestrator.inc/open/session/repo/repo-1" {
		t.Fatalf("result = %v", res)
	}
	sendMu.Lock()
	defer sendMu.Unlock()
	if sends != 1 {
		t.Fatalf("terminal send attempted %d times; it has no client id, so it must not be retried", sends)
	}
}

// A terminal orchestrator that was just started gets its boot time before the
// A terminal orchestrator whose agent records no turns cannot confirm the
// brief from activity alone: working then back at the prompt may be other work.
// The wait ends unconfirmed (exit 4), never "running".
func TestTaskStartTerminalOrchestratorWithoutHistoryStaysUnconfirmed(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("POST /api/v1/orchestrators", 201, `{"orchestrator":{"id":"repo-orchestrator","projectId":"repo"}}`)
	d.set("POST /api/v1/sessions/repo-orchestrator/conversation/messages", 409, `{"error":"conflict","code":"SESSION_MODE_MISMATCH","message":"no chat conversation"}`)
	d.set("POST /api/v1/sessions/repo-orchestrator/send", 200, `{"ok":true,"sessionId":"repo-orchestrator","message":"fix calc"}`)
	reads := 0
	d.setFunc("GET /api/v1/sessions/repo-orchestrator", func() (int, string) {
		d.mu.Lock()
		reads++
		state := "waiting_input"
		if reads <= 2 {
			state = "active"
		}
		d.mu.Unlock()
		return 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"` + state + `"}}}`
	})
	t.Setenv("AO_SESSION_ID", "")

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--wait", "--timeout", "10s", "--json")
	if got := ExitCode(err); got != 4 {
		t.Fatalf("exit = %d (%v), want 4: activity alone must not confirm a terminal orchestrator task", got, err)
	}
	if res := decodeTaskResult(t, out); res["status"] == "running" || res["status"] == "done" {
		t.Fatalf("result = %v", res)
	}
}

// needs_input exits 3 through the real entrypoint and is not reported as a CLI
// usage error, while a real usage error still is.
func TestTaskNeedsInputIsNotAUsageErrorEvent(t *testing.T) {
	const usageEvent = "POST /internal/telemetry/cli-usage-error"
	d := newTaskDaemon(t)
	d.set(usageEvent, 204, ``)
	d.set("GET /api/v1/sessions/repo-3", 200, `{"session":{"id":"repo-3","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	d.set("GET /api/v1/sessions/repo-3/conversation", 200, `{"turns":[{"id":"t1","state":"running"}],"activities":[{"turnId":"t1","activityKind":"approval","status":"pending"}]}`)

	out, _, err := executeCLIRoot(t, fakeClockDeps(), "task", "wait", "repo-3", "--json")
	if got := ExitCode(err); got != 3 {
		t.Fatalf("exit = %d (%v), want 3", got, err)
	}
	if res := decodeTaskResult(t, out); res["status"] != "needs_input" {
		t.Fatalf("result = %v", res)
	}
	if d.saw(usageEvent) {
		t.Fatal("needs_input was reported as a CLI usage error")
	}

	// Control: the same harness does see the event for a real usage error.
	_, _, err = executeCLIRoot(t, fakeClockDeps(), "task", "status", "bad id")
	if got := ExitCode(err); got != 2 {
		t.Fatalf("usage error exit = %d (%v), want 2", got, err)
	}
	if !d.saw(usageEvent) {
		t.Fatal("a usage error should still be reported as one")
	}
}

func TestTaskUnknownSubcommandIsAUsageError(t *testing.T) {
	_, _, err := executeCLI(t, fakeClockDeps(), "task", "statuz", "repo-1")
	if got := ExitCode(err); got != 2 {
		t.Fatalf("exit = %d (%v), want 2", got, err)
	}
	if !strings.Contains(err.Error(), `unknown command "statuz"`) {
		t.Fatalf("err = %v", err)
	}
	out, _, err := executeCLI(t, fakeClockDeps(), "task")
	if err != nil || !strings.Contains(out, "Exit codes: 0 started") {
		t.Fatalf("bare `ao task`: err = %v, out = %q", err, out)
	}
}

// A wait that runs out while the task is still queued must not look like a
// failure: the task is accepted and will run, and a retry would send it twice.
func TestTaskWaitTimeoutWhileQueuedExitsFour(t *testing.T) {
	const usageEvent = "POST /internal/telemetry/cli-usage-error"
	d := newTaskDaemon(t)
	d.set(usageEvent, 204, ``)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, `{"turns":[{"id":"t1","state":"running"},{"id":"t2","state":"queued"}]}`)

	out, _, err := executeCLIRoot(t, fakeClockDeps(), "task", "wait", "repo-orchestrator:t2", "--timeout", "30s", "--json")
	if got := ExitCode(err); got != 4 {
		t.Fatalf("exit = %d (%v), want 4", got, err)
	}
	res := decodeTaskResult(t, out)
	if res["status"] != "queued" || !strings.Contains(res["reason"].(string), "do not start it again") ||
		res["fix"] != "wait longer with `ao task wait repo-orchestrator:t2`, or check `ao session get repo-orchestrator`" {
		t.Fatalf("result = %v", res)
	}
	if d.saw(usageEvent) {
		t.Fatal("a queued timeout was reported as a CLI usage error")
	}
}

// A one-shot read of a queued task is not a failure either; like any other
// unfinished status it exits 0.
func TestTaskStatusQueuedExitsZero(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, `{"turns":[{"id":"t1","state":"running"},{"id":"t2","state":"queued"}]}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orchestrator:t2", "--json")
	if err != nil {
		t.Fatalf("exit = %d: %v", ExitCode(err), err)
	}
	if res := decodeTaskResult(t, out); res["status"] != "queued" {
		t.Fatalf("result = %v", res)
	}
}

// An orchestrator task is not done while a worker its turn started is still
// working, and it needs input when a worker does.
func TestTaskStatusFoldsTheOrchestratorsWorkers(t *testing.T) {
	orch := `{"turns":[{"id":"t2","state":"completed"}],"activities":[
		{"id":"a1","turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-3"}},
		{"id":"a2","turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-4"}}]}`
	worker := func(state, activity string) string {
		return `{"turns":[{"id":"w1","state":"` + state + `"}],"activities":[` + activity + `]}`
	}
	cases := []struct {
		name         string
		w3, w4       string
		wantStatus   string
		wantExit     int
		wantInReason string
	}{
		{name: "a worker still running", w3: worker("completed", ""), w4: worker("running", ""), wantStatus: "running", wantExit: 0, wantInReason: "still working: repo-4 (running)"},
		{name: "a worker needs input", w3: worker("running", `{"turnId":"w1","activityKind":"approval","status":"pending"}`), w4: worker("completed", ""), wantStatus: "needs_input", wantExit: 3, wantInReason: "worker repo-3 is waiting"},
		{name: "a worker failed", w3: worker("completed", ""), w4: `{"turns":[{"id":"w1","state":"failed","errorMessage":"tests failed"}]}`, wantStatus: "failed", wantExit: 1, wantInReason: "worker repo-4 failed: tests failed"},
		{name: "all finished", w3: worker("completed", ""), w4: worker("completed", ""), wantStatus: "done", wantExit: 0, wantInReason: "its 2 worker(s) finished"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newTaskDaemon(t)
			for _, id := range []string{"repo-orchestrator", "repo-3", "repo-4"} {
				d.set("GET /api/v1/sessions/"+id, 200, `{"session":{"id":"`+id+`","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
			}
			d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, orch)
			d.set("GET /api/v1/sessions/repo-3/conversation", 200, tc.w3)
			d.set("GET /api/v1/sessions/repo-4/conversation", 200, tc.w4)

			out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orchestrator:t2", "--json")
			if got := ExitCode(err); got != tc.wantExit {
				t.Fatalf("exit = %d (%v), want %d", got, err, tc.wantExit)
			}
			res := decodeTaskResult(t, out)
			if res["status"] != tc.wantStatus || !strings.Contains(res["reason"].(string), tc.wantInReason) {
				t.Fatalf("result = %v", res)
			}
			if !reflect.DeepEqual(res["sessionIds"], []any{"repo-orchestrator", "repo-3", "repo-4"}) {
				t.Fatalf("sessionIds = %v", res["sessionIds"])
			}
		})
	}
}

func TestTaskStartAgentOrBaseWithoutWorkerIsAUsageError(t *testing.T) {
	d := newTaskDaemon(t)
	for _, args := range [][]string{{"--base", "no-such-branch"}, {"--agent", "codex"}} {
		_, _, err := executeCLI(t, fakeClockDeps(), append([]string{"task", "start", "fix calc", "--project", "repo"}, args...)...)
		if got := ExitCode(err); got != 2 || !strings.Contains(err.Error(), "apply only with --worker") {
			t.Fatalf("%v: exit = %d (%v), want usage error 2", args, got, err)
		}
	}
	if d.saw("POST /api/v1/orchestrators") {
		t.Fatal("a usage error must not start the orchestrator")
	}
}

// Asking for a named chat turn on a terminal session is a lookup failure, not
// a report of whatever the terminal is doing.
func TestTaskStatusNamedTurnOnTerminalSessionFails(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"active"}}}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-1:t1", "--json")
	if got := ExitCode(err); got != 1 {
		t.Fatalf("exit = %d (%v), want 1", got, err)
	}
	if res := decodeTaskResult(t, out); res["status"] != "failed" || !strings.Contains(res["reason"].(string), "has no chat turn t1") {
		t.Fatalf("result = %v", res)
	}
	// The bare session id still reports terminal activity.
	out, _, err = executeCLI(t, fakeClockDeps(), "task", "status", "repo-1", "--json")
	if err != nil || decodeTaskResult(t, out)["status"] != "running" {
		t.Fatalf("bare id: err = %v, out = %s", err, out)
	}
}

// A failed turn read just before the deadline is reported as failed even when
// the optional sign-in guidance lookup runs past the deadline.
func TestTaskWaitKeepsAFailureWhenGuidanceRunsPastTheDeadline(t *testing.T) {
	d := newTaskDaemon(t)
	deps := fakeClockDeps()
	start := deps.Now()
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.setFunc("GET /api/v1/sessions/repo-orchestrator/conversation", func() (int, string) {
		if deps.Now().Sub(start) < time.Second {
			return 200, `{"turns":[{"id":"t1","state":"running"},{"id":"t2","state":"queued"}]}`
		}
		return 200, `{"turns":[{"id":"t1","state":"completed"},{"id":"t2","state":"failed","failureCode":"auth_required","errorMessage":"Not logged in"}]}`
	})
	d.setFunc("GET /api/v1/agents/auth-plans", func() (int, string) {
		time.Sleep(1200 * time.Millisecond) // longer than the 1s left
		return 200, `{"plans":[{"agentId":"claude-code","displayCommand":"claude auth login"}]}`
	})

	out, _, err := executeCLI(t, deps, "task", "wait", "repo-orchestrator:t2", "--timeout", "2s", "--json")
	if got := ExitCode(err); got != 1 {
		t.Fatalf("exit = %d (%v), want 1 (the failure that was read)", got, err)
	}
	res := decodeTaskResult(t, out)
	if res["status"] != "failed" || !strings.Contains(res["reason"].(string), "auth_required") {
		t.Fatalf("result = %v", res)
	}
}

// Exit 4 must match a read made at the end of the wait: a queued turn that was
// cancelled during the last sleep is reported as failed, not "will run".
func TestTaskWaitRereadsAQueuedTaskBeforeExitFour(t *testing.T) {
	d := newTaskDaemon(t)
	deps := fakeClockDeps()
	start := deps.Now()
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.setFunc("GET /api/v1/sessions/repo-orchestrator/conversation", func() (int, string) {
		if deps.Now().Sub(start) < 10*time.Second {
			return 200, `{"turns":[{"id":"t1","state":"running"},{"id":"t2","state":"queued"}]}`
		}
		return 200, `{"turns":[{"id":"t1","state":"running"},{"id":"t2","state":"cancelled"}]}`
	})

	out, _, err := executeCLI(t, deps, "task", "wait", "repo-orchestrator:t2", "--timeout", "10s", "--json")
	if got := ExitCode(err); got != 1 {
		t.Fatalf("exit = %d (%v), want 1", got, err)
	}
	if res := decodeTaskResult(t, out); res["status"] != "failed" || !strings.Contains(res["reason"].(string), "cancelled") {
		t.Fatalf("result = %v", res)
	}
}

// A worker is read at its latest turn: follow-up work the orchestrator sent it
// after its first turn keeps the task running, and an approval on that work
// makes the task need input.
func TestTaskStatusReadsAWorkersLatestTurn(t *testing.T) {
	orch := `{"turns":[{"id":"t2","state":"completed"}],"activities":[
		{"id":"a1","turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-3"}}]}`
	cases := []struct {
		name, worker string
		wantStatus   string
		wantExit     int
	}{
		{name: "follow-up turn running", worker: `{"turns":[{"id":"w1","state":"completed"},{"id":"w2","state":"running"}]}`, wantStatus: "running", wantExit: 0},
		{name: "follow-up turn waiting on an approval", worker: `{"turns":[{"id":"w1","state":"completed"},{"id":"w2","state":"running"}],"activities":[{"turnId":"w2","activityKind":"approval","status":"pending"}]}`, wantStatus: "needs_input", wantExit: 3},
		{name: "follow-up turn finished", worker: `{"turns":[{"id":"w1","state":"completed"},{"id":"w2","state":"completed"}]}`, wantStatus: "done", wantExit: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newTaskDaemon(t)
			for _, id := range []string{"repo-orchestrator", "repo-3"} {
				d.set("GET /api/v1/sessions/"+id, 200, `{"session":{"id":"`+id+`","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
			}
			d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, orch)
			d.set("GET /api/v1/sessions/repo-3/conversation", 200, tc.worker)

			out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orchestrator:t2", "--json")
			if got := ExitCode(err); got != tc.wantExit {
				t.Fatalf("exit = %d (%v), want %d", got, err, tc.wantExit)
			}
			if res := decodeTaskResult(t, out); res["status"] != tc.wantStatus {
				t.Fatalf("result = %v", res)
			}
		})
	}
}

// A retried orchestrator turn that succeeded is not failed by the worker an
// earlier, superseded attempt started; the earlier worker stays in sessionIds.
func TestTaskStatusRetrySupersedesAnEarlierAttemptsFailedWorker(t *testing.T) {
	d := newTaskDaemon(t)
	for _, id := range []string{"repo-orchestrator", "repo-3", "repo-4"} {
		d.set("GET /api/v1/sessions/"+id, 200, `{"session":{"id":"`+id+`","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	}
	d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, `{"turns":[
		{"id":"t1","state":"failed","errorMessage":"rate limited"},
		{"id":"t2","state":"completed","retryOfTurnId":"t1"}],"activities":[
		{"id":"a1","turnId":"t1","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-3"}},
		{"id":"a2","turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-4"}}]}`)
	d.set("GET /api/v1/sessions/repo-3/conversation", 200, `{"turns":[{"id":"w1","state":"failed","errorMessage":"tests failed"}]}`)
	d.set("GET /api/v1/sessions/repo-4/conversation", 200, `{"turns":[{"id":"w1","state":"completed"}]}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orchestrator:t1", "--json")
	if err != nil {
		t.Fatalf("exit = %d (%v), want 0", ExitCode(err), err)
	}
	res := decodeTaskResult(t, out)
	if res["status"] != "done" {
		t.Fatalf("result = %v", res)
	}
	if !reflect.DeepEqual(res["sessionIds"], []any{"repo-orchestrator", "repo-3", "repo-4"}) {
		t.Fatalf("sessionIds = %v", res["sessionIds"])
	}
}

// An earlier attempt's worker that cannot be read may still be working, so the
// task is not reported done even though the retry and its worker finished.
func TestTaskStatusUnreadEarlierWorkerKeepsTheTaskRunning(t *testing.T) {
	d := newTaskDaemon(t)
	for _, id := range []string{"repo-orchestrator", "repo-4"} {
		d.set("GET /api/v1/sessions/"+id, 200, `{"session":{"id":"`+id+`","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	}
	d.set("GET /api/v1/sessions/repo-3", 503, `{"error":"unavailable","code":"TEMPORARY","message":"try again"}`)
	d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, `{"turns":[
		{"id":"t1","state":"failed"},
		{"id":"t2","state":"completed","retryOfTurnId":"t1"}],"activities":[
		{"id":"a1","turnId":"t1","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-3"}},
		{"id":"a2","turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-4"}}]}`)
	d.set("GET /api/v1/sessions/repo-4/conversation", 200, `{"turns":[{"id":"w1","state":"completed"}]}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orchestrator:t1", "--json")
	if err != nil {
		t.Fatalf("exit = %d (%v), want 0", ExitCode(err), err)
	}
	res := decodeTaskResult(t, out)
	if res["status"] != "running" || !strings.Contains(res["reason"].(string), "repo-3 (could not be read") {
		t.Fatalf("result = %v", res)
	}
}

// A worker's running turn with a pending approval is reported as needs_input
// even when a queued follow-up turn comes after it.
func TestTaskStatusWorkerApprovalBeforeAQueuedFollowUp(t *testing.T) {
	d := newTaskDaemon(t)
	for _, id := range []string{"repo-orchestrator", "repo-3"} {
		d.set("GET /api/v1/sessions/"+id, 200, `{"session":{"id":"`+id+`","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	}
	d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, `{"turns":[{"id":"t2","state":"completed"}],"activities":[
		{"id":"a1","turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-3"}}]}`)
	d.set("GET /api/v1/sessions/repo-3/conversation", 200, `{"turns":[
		{"id":"w1","state":"running"},
		{"id":"w2","state":"queued"}],"activities":[
		{"id":"p1","turnId":"w1","activityKind":"approval","status":"pending"}]}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orchestrator:t2", "--json")
	if got := ExitCode(err); got != 3 {
		t.Fatalf("exit = %d (%v), want 3", got, err)
	}
	res := decodeTaskResult(t, out)
	if res["status"] != "needs_input" || !strings.Contains(res["reason"].(string), "repo-3") {
		t.Fatalf("result = %v", res)
	}
	// The fix names the worker to answer, not the orchestrator in sessionIds[0].
	// It then says how to keep following the original task.
	if fix := res["fix"].(string); !strings.HasPrefix(fix, "answer the pending request in session repo-3 ") || !strings.HasSuffix(fix, "`ao task wait repo-orchestrator:t2`") {
		t.Fatalf("fix = %q; want it to name worker repo-3, then `ao task wait repo-orchestrator:t2`", fix)
	}
}

// A task waiting on its own session's approval names that session in fix.
func TestTaskNeedsInputFixNamesTheSession(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-3", 200, `{"session":{"id":"repo-3","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	d.set("GET /api/v1/sessions/repo-3/conversation", 200, `{"turns":[{"id":"t1","state":"running"}],"activities":[{"turnId":"t1","activityKind":"approval","status":"pending"}]}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-3", "--json")
	if got := ExitCode(err); got != 3 {
		t.Fatalf("exit = %d (%v), want 3", got, err)
	}
	if res := decodeTaskResult(t, out); !strings.Contains(res["fix"].(string), "session repo-3") {
		t.Fatalf("result = %v", res)
	}
}

// An orchestrator that accepted the message without a turn id may still run
// the task: the result must not read as "nothing was created".
func TestTaskStartAcceptedWithoutTurnIDSaysCheckBeforeResending(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("POST /api/v1/orchestrators", 201, `{"orchestrator":{"id":"repo-orchestrator","projectId":"repo"}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.set("POST /api/v1/sessions/repo-orchestrator/conversation/messages", 202, `{"state":"queued","duplicate":false}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--json")
	if got := ExitCode(err); got != 1 {
		t.Fatalf("exit = %d (%v), want 1", got, err)
	}
	res := decodeTaskResult(t, out)
	if res["taskId"] != "" || !strings.Contains(res["reason"].(string), "may still run") ||
		!strings.Contains(res["fix"].(string), "run the same command again with `--request-id ") {
		t.Fatalf("result = %v", res)
	}
}

// Cancelling during the final queued re-read is an interrupted wait, not exit 4
// from the stale queued observation.
func TestTaskWaitCancelledDuringTheFinalReadIsInterrupted(t *testing.T) {
	d := newTaskDaemon(t)
	deps := fakeClockDeps()
	start := deps.Now()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.setFunc("GET /api/v1/sessions/repo-orchestrator/conversation", func() (int, string) {
		if deps.Now().Sub(start) >= 5*time.Second {
			cancel() // the caller gives up during the final read
		}
		return 200, `{"turns":[{"id":"t1","state":"running"},{"id":"t2","state":"queued"}]}`
	})

	c := &commandContext{deps: deps.withDefaults()}
	res := c.waitTask(ctx, taskResult{TaskID: "repo-orchestrator:t2"}, 5*time.Second, false)
	if !res.waitInterrupted || res.waitTimedOut || res.Status != taskStatusQueued || res.TaskID != "repo-orchestrator:t2" || !strings.Contains(res.Reason, "do not start it again") {
		t.Fatalf("result = %+v; want an interrupted wait for the known task id, not exit 4 from a stale reading", res)
	}
}

// A transient status-read failure (503) right after a worker task is created
// keeps its task id and does not end `start --wait`; the next read succeeds.
func TestTaskStartWaitRetriesATransientReadFailure(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("POST /api/v1/orchestrators/delegate", 202, `{"ok":true,"workerId":"repo-1"}`)
	reads := 0
	d.setFunc("GET /api/v1/sessions/repo-1", func() (int, string) {
		reads++
		if reads <= 2 {
			return 503, `{"error":"unavailable","code":"TEMPORARY","message":"try again"}`
		}
		return 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"waiting_input"}}}`
	})
	d.set("GET /api/v1/sessions/repo-1/conversation", 200, `{"turns":[{"id":"t1","state":"completed"}]}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--worker", "--wait", "--json")
	if err != nil {
		t.Fatalf("exit = %d (%v), want 0", ExitCode(err), err)
	}
	if res := decodeTaskResult(t, out); res["status"] != "done" || res["taskId"] != "repo-1" {
		t.Fatalf("result = %v", res)
	}
}

// `ao task wait` keeps polling through a transient read failure, but a
// permanent lookup error (unknown session) still ends it at once.
func TestTaskWaitTransientVersusPermanentReadFailures(t *testing.T) {
	d := newTaskDaemon(t)
	reads := 0
	d.setFunc("GET /api/v1/sessions/repo-1", func() (int, string) {
		reads++
		if reads == 1 {
			return 503, `{"error":"unavailable","code":"TEMPORARY","message":"try again"}`
		}
		return 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"waiting_input"}}}`
	})
	d.set("GET /api/v1/sessions/repo-1/conversation", 200, `{"turns":[{"id":"t1","state":"completed"}]}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-1", "--json")
	if err != nil || decodeTaskResult(t, out)["status"] != "done" {
		t.Fatalf("transient: err = %v, out = %s", err, out)
	}

	out, _, err = executeCLI(t, fakeClockDeps(), "task", "wait", "repo-9", "--json")
	if got := ExitCode(err); got != 1 {
		t.Fatalf("permanent: exit = %d (%v), want 1", got, err)
	}
	if res := decodeTaskResult(t, out); !strings.HasPrefix(res["reason"].(string), "session repo-9 not found: ") {
		t.Fatalf("permanent: result = %v", res)
	}
}

// Exit 4 needs a successful final read that still says queued; a failed final
// read is a status-read failure for the known task id.
// A failed final read is still a submitted, unconfirmed task: exit 4 with a
// check-first fix, never a failure that invites a retry.
func TestTaskWaitFailedFinalReadSaysCheckFirst(t *testing.T) {
	d := newTaskDaemon(t)
	deps := fakeClockDeps()
	start := deps.Now()
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.setFunc("GET /api/v1/sessions/repo-orchestrator/conversation", func() (int, string) {
		if deps.Now().Sub(start) >= 5*time.Second {
			return 503, `{"error":"unavailable","code":"TEMPORARY","message":"try again"}`
		}
		return 200, `{"turns":[{"id":"t1","state":"running"},{"id":"t2","state":"queued"}]}`
	})

	out, _, err := executeCLI(t, deps, "task", "wait", "repo-orchestrator:t2", "--timeout", "5s", "--json")
	if got := ExitCode(err); got != 4 {
		t.Fatalf("exit = %d (%v), want 4", got, err)
	}
	res := decodeTaskResult(t, out)
	if res["taskId"] != "repo-orchestrator:t2" || !strings.Contains(res["reason"].(string), "final status read failed") || !strings.Contains(res["reason"].(string), "(TEMPORARY)") || !strings.Contains(res["reason"].(string), "do not start it again") ||
		res["fix"] != "check `ao task status repo-orchestrator:t2` before doing anything else" {
		t.Fatalf("result = %v", res)
	}
}

// A cancel during the last sleep is an interruption, not a timeout.
func TestTaskWaitCancelledDuringSleepIsInterrupted(t *testing.T) {
	d := newTaskDaemon(t)
	deps := fakeClockDeps()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sleep := deps.Sleep
	deps.Sleep = func(dur time.Duration) {
		sleep(dur)
		cancel() // the caller gives up while the wait sleeps
	}
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"provisioning"}}`)

	c := &commandContext{deps: deps.withDefaults()}
	res := c.waitTask(ctx, taskResult{TaskID: "repo-1"}, time.Second, false)
	if !res.waitInterrupted || !strings.Contains(res.Reason, "the wait was interrupted") || res.TaskID != "repo-1" {
		t.Fatalf("result = %+v; want an interrupted wait, not a timeout", res)
	}
}

// After a lost reply, an API error on the retry leaves the outcome unknown,
// so the result keeps the recovery handle instead of a plain failure.
func TestTaskStartLostReplyThenAPIErrorKeepsTheRecoveryHandle(t *testing.T) {
	d := newTaskDaemon(t)
	calls := 0
	d.setFunc("POST /api/v1/orchestrators/delegate", func() (int, string) {
		calls++
		if calls == 1 {
			return -1, "" // reply lost
		}
		return 409, `{"error":"conflict","code":"CLIENT_REQUEST_INCOMPLETE","message":"request still being recorded"}`
	})

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--worker", "--json")
	if got := ExitCode(err); got != 1 {
		t.Fatalf("exit = %d (%v), want 1", got, err)
	}
	res := decodeTaskResult(t, out)
	if !strings.Contains(res["reason"].(string), "could not confirm that the worker started") ||
		!strings.Contains(res["fix"].(string), "run the same command again with `--request-id ") {
		t.Fatalf("result = %v", res)
	}
}

// The project's saved orchestrator agent is not probed before the daemon names
// the running orchestrator: an existing orchestrator on a ready agent gets the
// brief even when the newly saved agent is signed out.
func TestTaskStartChecksTheRunningOrchestratorsAgentNotTheSavedOne(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/projects/repo", 200, `{"project":{"id":"repo","path":"/tmp/repo","config":{"worker":{"agent":"claude-code"},"orchestrator":{"agent":"codex"}}}}`)
	d.set("POST /api/v1/agents/codex/probe", 200, `{"agent":{"id":"codex","authStatus":"unauthorized"},"supported":true,"installed":true}`)
	d.set("POST /api/v1/orchestrators", 201, `{"orchestrator":{"id":"repo-orchestrator","projectId":"repo"}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	d.set("POST /api/v1/sessions/repo-orchestrator/conversation/messages", 202, `{"turnId":"t2","state":"running"}`)
	d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, `{"turns":[{"id":"t2","state":"running"}]}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--json")
	if err != nil {
		t.Fatalf("exit = %d (%v), want 0", ExitCode(err), err)
	}
	if res := decodeTaskResult(t, out); res["taskId"] != "repo-orchestrator:t2" {
		t.Fatalf("result = %v", res)
	}
	if d.saw("POST /api/v1/agents/codex/probe") {
		t.Fatal("the saved orchestrator agent must not be probed before the running session is known")
	}
}

// Settle time is measured from when the reading was taken: a running reading
// that started before the deadline but had not yet run for 5 s does not become
// settled because the read itself finished after the deadline.
func TestTaskWaitSettleCannotPassAfterTheDeadline(t *testing.T) {
	d := newTaskDaemon(t)
	deps := fakeClockDeps()
	start := deps.Now()
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	var mu sync.Mutex
	d.setFunc("GET /api/v1/sessions/repo-orchestrator/conversation", func() (int, string) {
		mu.Lock()
		defer mu.Unlock()
		elapsed := deps.Now().Sub(start)
		if elapsed < time.Second {
			return 200, `{"turns":[{"id":"t0","state":"running"},{"id":"t2","state":"queued"}]}`
		}
		if elapsed >= 5*time.Second {
			deps.Sleep(time.Second) // this read itself runs past the 5.5 s deadline
		}
		return 200, `{"turns":[{"id":"t0","state":"completed"},{"id":"t2","state":"running"}]}`
	})

	out, _, err := executeCLI(t, deps, "task", "wait", "repo-orchestrator:t2", "--timeout", "5500ms", "--json")
	if got := ExitCode(err); got != 4 {
		t.Fatalf("exit = %d (%v), want 4 (not confirmed): the turn ran only 4 s before the deadline", got, err)
	}
	if res := decodeTaskResult(t, out); res["status"] != "running" || !strings.Contains(res["reason"].(string), "only just started") {
		t.Fatalf("result = %v", res)
	}
}

// The settle clock starts when the running turn is first seen, at the end of
// that read, not when the read began.
func TestTaskWaitSettleStartsWhenRunningIsFirstSeen(t *testing.T) {
	d := newTaskDaemon(t)
	deps := fakeClockDeps()
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	var mu sync.Mutex
	var seenAt time.Time
	d.setFunc("GET /api/v1/sessions/repo-1/conversation", func() (int, string) {
		mu.Lock()
		defer mu.Unlock()
		if seenAt.IsZero() {
			deps.Sleep(2 * time.Second) // the first running read is slow
			seenAt = deps.Now()
		}
		return 200, `{"turns":[{"id":"t1","state":"running"}]}`
	})

	out, _, err := executeCLI(t, deps, "task", "wait", "repo-1", "--json")
	if err != nil {
		t.Fatalf("exit = %d (%v), want 0", ExitCode(err), err)
	}
	if res := decodeTaskResult(t, out); res["status"] != "running" {
		t.Fatalf("result = %v", res)
	}
	mu.Lock()
	defer mu.Unlock()
	if settled := deps.Now().Sub(seenAt); settled < 5*time.Second {
		t.Fatalf("confirmed %s after the turn was first seen running; want at least 5s", settled)
	}
}

// A finished worker task stays done once its session is archived, as it is
// after a merge; the same holds for an orchestrator task's archived worker.
func TestTaskStatusArchivedAfterFinishingStaysDone(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-2", 200, `{"session":{"id":"repo-2","harness":"claude-code","mode":"chat","provisionState":"ready","isTerminated":true,"activity":{"state":"exited"}}}`)
	d.set("GET /api/v1/sessions/repo-2/conversation", 200, `{"turns":[{"id":"t1","state":"completed"}]}`)
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-2", "--json")
	if err != nil || decodeTaskResult(t, out)["status"] != "done" {
		t.Fatalf("worker task: err = %v, out = %s", err, out)
	}

	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, `{"turns":[{"id":"t2","state":"completed"}],"activities":[
		{"id":"a1","turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-2"}}]}`)
	out, _, err = executeCLI(t, fakeClockDeps(), "task", "status", "repo-orchestrator:t2", "--json")
	if err != nil {
		t.Fatalf("orchestrator task: exit = %d (%v), want 0", ExitCode(err), err)
	}
	if res := decodeTaskResult(t, out); res["status"] != "done" {
		t.Fatalf("orchestrator task: result = %v", res)
	}
}

// A worker archived before its turn finished still fails the task.
func TestTaskStatusArchivedBeforeFinishingFails(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-2", 200, `{"session":{"id":"repo-2","harness":"claude-code","mode":"chat","provisionState":"ready","isTerminated":true,"activity":{"state":"exited"}}}`)
	d.set("GET /api/v1/sessions/repo-2/conversation", 200, `{"turns":[{"id":"t1","state":"running"}]}`)
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-2", "--json")
	if got := ExitCode(err); got != 1 {
		t.Fatalf("exit = %d (%v), want 1", got, err)
	}
	if res := decodeTaskResult(t, out); !strings.Contains(res["reason"].(string), "archived before the task finished") {
		t.Fatalf("result = %v", res)
	}
}

// A project's Chat orchestrators share one conversation, so a goal is followed
// to the one that holds it now, over real storage and the daemon's routes.
func TestTaskFollowsAGoalToTheOrchestratorThatTookOver(t *testing.T) {
	ctx := context.Background()
	cfg := setConfigEnv(t)
	store := sqlitetest.MustOpen(t)
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(store.UpsertProject(ctx, domain.ProjectRecord{ID: "repo", Path: t.TempDir(), RegisteredAt: start}))

	var conv domain.ConversationRecord
	orchestrator := func(at time.Time) domain.SessionRecord {
		t.Helper()
		rec, err := store.CreateSession(ctx, domain.SessionRecord{
			ProjectID: "repo", Kind: domain.KindOrchestrator, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeChat,
			ProvisionState: domain.SessionProvisionProvisioning, CreatedAt: at, UpdatedAt: at,
			Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: at},
		})
		must(err)
		conv, err = store.CreateConversation(ctx, "conv-"+string(rec.ID), domain.ConversationScopeProject, "repo", rec.ID, at)
		must(err)
		return rec
	}
	send := func(rec domain.SessionRecord, turn string, at time.Time) {
		t.Helper()
		_, err := store.AppendUserMessage(ctx, conv.ID, rec.ID, "", domain.ConversationMessage{
			ID: "message-" + turn, Role: domain.MessageRoleUser, Origin: domain.MessageOriginAutomation,
			Text: turn, ClientMessageID: domain.GoalMessageIDPrefix + turn,
		}, turn, at)
		must(err)
	}
	update := func(rec domain.SessionRecord, change func(*domain.SessionRecord)) {
		t.Helper()
		got, _, err := store.GetSession(ctx, rec.ID)
		must(err)
		change(&got)
		must(store.UpdateSession(ctx, got))
	}
	ready := func(rec domain.SessionRecord) {
		t.Helper()
		_, err := store.SetSessionProvisionState(ctx, rec.ID, domain.SessionProvisionReady, "", time.Now())
		must(err)
	}
	settle := func(turn string, state domain.TurnState, message string) {
		t.Helper()
		must(store.SettleTurnByID(ctx, turn, state, message, time.Now()))
	}

	router := httpd.NewRouterWithControl(config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, httpd.APIDeps{
		Conversations: chatsvc.New(chatsvc.Options{Store: store, Sessions: store, PageReader: chatsvc.SnapshotPageReaderFunc(
			func(ctx context.Context, conversationID string, before, after, limit int64) (chatsvc.ConversationRows, error) {
				rows, err := store.LoadConversationSnapshotRange(ctx, conversationID, before, after, limit)
				return chatsvc.ConversationRows{
					Conversation: rows.Conversation, ActiveBranch: rows.ActiveBranch, Turns: rows.Turns, Messages: rows.Messages,
					Activities: rows.Activities, BatchedDeliveries: rows.BatchedDeliveries,
					OldestSequence: rows.OldestSequence, HasMoreBefore: rows.HasMoreBefore,
				}, err
			})}),
		Sessions:   sessionsvc.NewWithDeps(sessionsvc.Deps{Store: store}),
		Backlog:    backlogsvc.New(backlogsvc.Deps{Store: store}),
		Reports:    reportsvc.New(reportsvc.Deps{Store: store}),
		TaskStatus: daemonTaskStatus,
	}, httpd.ControlDeps{})
	var listFails atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if listFails.Load() && r.URL.Path == "/api/v1/sessions" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		router.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	writeRunFileFor(t, cfg, server)
	clearCallerEnv(t)

	// output records what the agent did on a turn at one moment.
	output := func(turn, item string, kind domain.ActivityKind, status domain.ActivityStatus, detail string, at time.Time) {
		t.Helper()
		must(store.UpsertActivity(ctx, conv.ID, "provider-"+turn, domain.ConversationActivity{
			ID: item, ProviderItemID: item, Kind: kind, Status: status, Summary: item, Detail: []byte(detail),
		}, at))
	}
	begin := func(turn string, at time.Time) {
		t.Helper()
		must(store.MarkTurnDispatching(ctx, turn))
		must(store.BindTurnToProvider(ctx, turn, "provider-"+turn, at))
	}

	first := orchestrator(start)
	for i, turn := range []string{"done-goal", "failed-goal", "handed-on-goal", "running-goal", "queued-goal"} {
		send(first, turn, start.Add(time.Duration(i+1)*time.Second))
	}
	settle("done-goal", domain.TurnStateCompleted, "")
	settle("failed-goal", domain.TurnStateFailed, "provider gave up")

	// handed-on-goal's turn ended with a worker still working and a task still queued.
	worker, err := store.CreateSession(ctx, domain.SessionRecord{
		ProjectID: "repo", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeChat,
		ProvisionState: domain.SessionProvisionProvisioning, CreatedAt: start, UpdatedAt: start,
		Activity: domain.Activity{State: domain.ActivityActive, LastActivityAt: start},
	})
	must(err)
	workerConv, err := store.CreateConversation(ctx, "conv-"+string(worker.ID), domain.ConversationScopeSession, "repo", worker.ID, start)
	must(err)
	_, err = store.AppendUserMessage(ctx, workerConv.ID, worker.ID, "", domain.ConversationMessage{
		ID: "message-work", Role: domain.MessageRoleUser, Origin: domain.MessageOriginAutomation, Text: "work",
	}, "work", start)
	must(err)
	must(store.MarkTurnDispatching(ctx, "work"))
	ready(worker)
	begin("handed-on-goal", start)
	output("handed-on-goal", "spawn", domain.ActivityKindAOAction, domain.ActivityStatusCompleted,
		`{"action":"session.spawned","targetSessionId":"`+string(worker.ID)+`"}`, start)
	settle("handed-on-goal", domain.TurnStateCompleted, "")
	_, err = store.EnqueueBacklogTask(ctx, domain.BacklogTask{
		ID: "queued-task", ProjectID: "repo", Name: "queued", Prompt: "queued", Priority: domain.BacklogNormal,
		CreatedAt: start, OriginTurnID: "handed-on-goal",
	})
	must(err)
	begin("running-goal", start.Add(time.Second))
	output("running-goal", "read-files", domain.ActivityKindCommand, domain.ActivityStatusRunning, `{}`, start.Add(5*time.Second))
	ready(first)

	// route is what `--until done` and session_wait read; turn "" is the latest.
	route := func(session domain.SessionID, turn string) domain.TaskStatus {
		t.Helper()
		res, err := http.Get(server.URL + "/api/v1/sessions/" + string(session) + "/task?turn=" + turn)
		must(err)
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		must(err)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("task status of %s turn %q: %d %s", session, turn, res.StatusCode, body)
		}
		var got domain.TaskStatus
		must(json.Unmarshal(body, &got))
		return got
	}
	want := func(step string, asked domain.SessionID, turn, status, goal string, holder domain.SessionID) {
		t.Helper()
		got := route(asked, turn)
		if got.Status != status || got.TurnID != goal || got.TaskID != string(asked)+":"+goal || !slices.Equal(got.SessionIDs, []string{string(holder)}) {
			t.Errorf("%s: task %s turn %q = %s %s %v (%s), want %s %s:%s [%s]",
				step, asked, turn, got.Status, got.TaskID, got.SessionIDs, got.Reason, status, asked, goal, holder)
		}
	}

	handedOn := func(step string, asked, holder domain.SessionID, status string, waiting ...string) {
		t.Helper()
		out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", string(asked)+":handed-on-goal", "--json")
		res := decodeTaskResult(t, out)
		got := route(asked, "handed-on-goal")
		if res["status"] != status || got.Status != status || !slices.Equal(got.SessionIDs, []string{string(holder), string(worker.ID)}) {
			t.Errorf("%s: goal with workers = %v / %s %v (%s), want %s [%s %s]", step, res["status"], got.Status, got.SessionIDs, got.Reason, status, holder, worker.ID)
		}
		for _, part := range waiting {
			if !strings.Contains(got.Reason, part) {
				t.Errorf("%s: goal with workers reason %q, want it to name %q", step, got.Reason, part)
			}
		}
	}
	handedOn("before", first.ID, first.ID, taskStatusRunning, string(worker.ID), "queued")

	// The swarm record reads a goal with no app request behind it.
	bare, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://127.0.0.1", nil)
	must(err)
	alone, err := daemonTaskStatus(bare, router, string(first.ID), "handed-on-goal", nil, nil, nil)
	if err != nil || alone.Status != taskStatusRunning || !slices.Equal(alone.SessionIDs, []string{string(first.ID), string(worker.ID)}) || !strings.Contains(alone.Reason, "queued") {
		t.Fatalf("goal read with no app request = %+v, %v", alone, err)
	}
	if !slices.Contains(alone.Turns, "handed-on-goal") {
		t.Fatalf("goal turns = %v", alone.Turns)
	}
	// A worker is read by itself, a terminal one too, and a gone one says so.
	reading := bare.WithContext(domain.WithWorkerRead(context.Background()))
	busy, err := daemonTaskStatus(reading, router, string(worker.ID), "", nil, nil, nil)
	if err != nil || busy.TurnID == "" || busy.Status == taskStatusDone || busy.Status == taskStatusFailed {
		t.Fatalf("worker read = %+v, %v", busy, err)
	}
	terminal, err := store.CreateSession(context.Background(), domain.SessionRecord{
		ProjectID: "repo", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeTUI,
		CreatedAt: time.Now(), UpdatedAt: time.Now(),
	})
	must(err)
	if got, err := daemonTaskStatus(reading, router, string(terminal.ID), "", nil, nil, nil); err != nil || got.Status == "" || got.TurnID != "" {
		t.Fatalf("terminal worker read = %+v, %v", got, err)
	}
	_, err = daemonTaskStatus(reading, router, "repo-999", "", nil, nil, nil)
	var gone apiResponseError
	if !errors.As(err, &gone) || gone.ErrorBody.Code != "SESSION_NOT_FOUND" {
		t.Fatalf("a deleted session read = %v", err)
	}

	// failed is a goal that ended with the first orchestrator: it keeps its own
	// error and says how to start it again.
	failed := func(step, turn string, holder domain.SessionID, reasons ...string) {
		t.Helper()
		got := route(first.ID, turn)
		if got.Status != taskStatusFailed || !strings.Contains(got.Fix, "--request-id") || !slices.Equal(got.SessionIDs, []string{string(holder)}) {
			t.Errorf("%s: %s = %s %v (fix %q), want failed [%s] with a new --request-id", step, turn, got.Status, got.SessionIDs, got.Fix, holder)
		}
		for _, part := range reasons {
			if !strings.Contains(got.Reason, part) {
				t.Errorf("%s: %s reason %q, want it to name %q", step, turn, got.Reason, part)
			}
		}
	}
	const cutOff = "controller ended before the turn completed"
	var second domain.SessionRecord
	steps := []func(){
		func() {
			// What a restart does to the orchestrator it replaces.
			must(store.CloseRetiredController(ctx, first.ID, time.Now()))
			update(first, func(rec *domain.SessionRecord) { rec.IsTerminated = true })
			handedOn("restarting", first.ID, first.ID, taskStatusRunning, string(worker.ID), "queued")
			want("restarting", first.ID, "done-goal", taskStatusDone, "done-goal", first.ID)
			failed("restarting", "running-goal", first.ID, cutOff)
			want("restarting", first.ID, "queued-goal", taskStatusQueued, "queued-goal", first.ID)
		},
		func() {
			second = orchestrator(start.Add(time.Minute))
			send(second, "later-goal", start.Add(2*time.Minute))
			settle("later-goal", domain.TurnStateCompleted, "")
			// A goal that ended does not read starting again while the new one starts.
			want("still starting", second.ID, "done-goal", taskStatusDone, "done-goal", second.ID)
			if got := route(second.ID, "queued-goal"); got.Status != taskStatusStarting {
				t.Errorf("waiting goal while the new orchestrator starts = %s (%s), want starting", got.Status, got.Reason)
			}
			ready(second)
			want("restarted", first.ID, "done-goal", taskStatusDone, "done-goal", second.ID)
			failed("restarted", "running-goal", second.ID, "restarted", cutOff)
			want("restarted", first.ID, "queued-goal", taskStatusQueued, "queued-goal", second.ID)
			failed("restarted", "failed-goal", second.ID, "restarted", "provider gave up")
			// "latest" of the ended session never answers for another goal.
			if got := route(first.ID, ""); got.TurnID != "" || !slices.Equal(got.SessionIDs, []string{string(first.ID)}) {
				t.Errorf("latest of the ended session = %s %q %v (%s), want only that session", got.Status, got.TurnID, got.SessionIDs, got.Reason)
			}
			handedOn("restarted", first.ID, second.ID, taskStatusRunning, string(worker.ID), "queued")
			handedOn("restarted, by the new id", second.ID, second.ID, taskStatusRunning, string(worker.ID), "queued")
			// The id `ao task start --request-id` answers with afterwards.
			want("restarted", second.ID, "queued-goal", taskStatusQueued, "queued-goal", second.ID)
			if got := route(first.ID, "no-such-goal"); got.Status != taskStatusFailed || !strings.Contains(got.Reason, "no-such-goal is not in") || got.Fix != "" {
				t.Errorf("unknown goal = %s (%s), want failed as not in the history", got.Status, got.Reason)
			}
		},
		func() {
			begin("queued-goal", start.Add(3*time.Minute))
			output("queued-goal", "write-notes", domain.ActivityKindCommand, domain.ActivityStatusCompleted, `{}`, start.Add(3*time.Minute))
			output("queued-goal", "may-i", domain.ActivityKindApproval, domain.ActivityStatusPending, `{}`, start.Add(3*time.Minute))
			want("picked up", first.ID, "queued-goal", taskStatusNeedsInput, "queued-goal", second.ID)
			output("queued-goal", "may-i", domain.ActivityKindApproval, domain.ActivityStatusResolved, `{}`, start.Add(3*time.Minute))
			want("picked up", first.ID, "queued-goal", taskStatusRunning, "queued-goal", second.ID)
		},
		func() {
			must(store.AppendAssistantDelta(ctx, conv.ID, "answer", "provider-queued-goal", "notes written", "message-answer", start.Add(3*time.Minute)))
			settle("queued-goal", domain.TurnStateCompleted, "")
		},
	}
	deps := fakeClockDeps()
	sleep := deps.Sleep
	deps.Sleep = func(d time.Duration) {
		sleep(d)
		if len(steps) > 0 {
			step := steps[0]
			steps = steps[1:]
			step()
		}
	}
	id := string(first.ID) + ":queued-goal"
	out, _, err := executeCLI(t, deps, "task", "wait", id, "--until", "done", "--json")
	var res map[string]any
	must(json.Unmarshal([]byte(out), &res))
	if err != nil || res["status"] != taskStatusDone || res["taskId"] != id || res["reply"] != "notes written" || len(steps) != 0 {
		t.Fatalf("wait open across the restart = %v (%v), %d steps left", res, err, len(steps))
	}
	settle("work", domain.TurnStateCompleted, "")
	_, err = store.RemoveBacklogTask(ctx, "queued-task", time.Now())
	must(err)
	handedOn("workers finished", first.ID, second.ID, taskStatusDone)

	// Read by a later orchestrator's own id, as a repeated start does, a failed
	// goal names the one that ran it, going by the times in the reply.
	says := func(step string, asked domain.SessionID, turn, named string) {
		t.Helper()
		got := route(asked, turn)
		sentence := "the project's orchestrator was restarted or replaced after " + named + " was given this goal"
		if got.Status != taskStatusFailed ||
			named != "" && (!strings.HasPrefix(got.Reason, sentence) || !strings.Contains(got.Fix, "--request-id")) ||
			named == "" && (strings.Contains(got.Reason, "restarted") || got.Fix != "") {
			t.Errorf("%s: %s = %s (%s, fix %q), want the sentence to name %q", step, turn, got.Status, got.Reason, got.Fix, named)
		}
	}
	retire := func(rec domain.SessionRecord) {
		t.Helper()
		must(store.CloseRetiredController(ctx, rec.ID, time.Now()))
		update(rec, func(got *domain.SessionRecord) { got.IsTerminated = true })
	}
	says("ran at the first", second.ID, "running-goal", string(first.ID))
	says("never started", second.ID, "failed-goal", "")

	later := start.Add(10 * time.Minute)
	retire(second)
	third := orchestrator(later.Add(700 * time.Millisecond))
	send(third, "early-goal", later)
	ready(third)
	begin("early-goal", later.Add(900*time.Millisecond))
	settle("early-goal", domain.TurnStateFailed, "provider gave up")
	says("started in the orchestrator's first second", third.ID, "early-goal", "")

	retire(third)
	fourth := orchestrator(later.Add(time.Minute))
	send(fourth, "moved-goal", later)
	retire(fourth)
	fifth := orchestrator(later.Add(2 * time.Minute))
	ready(fifth)
	begin("moved-goal", later.Add(3*time.Minute))
	settle("moved-goal", domain.TurnStateFailed, "provider gave up")
	says("waited at the fourth, ran at the fifth", fifth.ID, "moved-goal", "")

	retire(fifth)
	sixth := orchestrator(later.Add(4 * time.Minute))
	ready(sixth)
	says("ran two orchestrators back", sixth.ID, "moved-goal", string(fifth.ID))
	says("ran in its orchestrator's first second", sixth.ID, "early-goal", "it")
	says("ran at the first, much later", sixth.ID, "running-goal", string(first.ID))

	listFails.Store(true)
	out, _, err = executeCLI(t, deps, "task", "wait", string(sixth.ID)+":moved-goal", "--json")
	listFails.Store(false)
	res = decodeTaskResult(t, out)
	if reason, _ := res["reason"].(string); ExitCode(err) != 1 || !strings.HasPrefix(reason, "the project's orchestrator was restarted or replaced after it was given this goal") {
		t.Errorf("with no orchestrator list: exit %d, %v", ExitCode(err), res)
	}

	// A worker's turn is not a project's goal, whatever its times say.
	other, err := store.CreateSession(ctx, domain.SessionRecord{
		ProjectID: "repo", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeChat,
		ProvisionState: domain.SessionProvisionProvisioning, CreatedAt: later, UpdatedAt: later,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: later},
	})
	must(err)
	otherConv, err := store.CreateConversation(ctx, "conv-"+string(other.ID), domain.ConversationScopeSession, "repo", other.ID, later)
	must(err)
	_, err = store.AppendUserMessage(ctx, otherConv.ID, other.ID, "", domain.ConversationMessage{
		ID: "message-old-work", Role: domain.MessageRoleUser, Origin: domain.MessageOriginAutomation, Text: "work",
	}, "old-work", later)
	must(err)
	ready(other)
	begin("old-work", start)
	settle("old-work", domain.TurnStateFailed, "provider gave up")
	says("a worker", other.ID, "old-work", "")
}

func TestTaskStartRepeatedAfterARestartSaysSo(t *testing.T) {
	const replaced = "the project's orchestrator was restarted or replaced after repo-old was given this goal, and the goal failed: "
	for name, tc := range map[string]struct{ failure, reason, fix string }{
		"cut off by the restart":      {`"errorMessage":"controller ended before the turn completed"`, replaced + "controller ended before the turn completed", "new --request-id"},
		"a sign-in keeps its own fix": {`"failureCode":"auth_required"`, replaced + "the agent's turn failed (auth_required)", "claude auth login"},
	} {
		t.Run(name, func(t *testing.T) {
			d := chatOrchestratorDaemon(t)
			d.set("GET /api/v1/sessions", 200, `{"sessions":[{"id":"repo-old","projectId":"repo","mode":"chat","isTerminated":true,"createdAt":"2027-01-01T00:00:00Z"}]}`)
			d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","projectId":"repo","kind":"orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","createdAt":"2027-01-02T00:00:00.5Z","activity":{"state":"waiting_input"}}}`)
			d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, `{"turns":[{"id":"t2","state":"failed","startedAt":"2027-01-01T12:00:00Z",`+tc.failure+`}]}`)

			out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--request-id", "g1", "--json")
			res := decodeTaskResult(t, out)
			fix, _ := res["fix"].(string)
			if ExitCode(err) != 1 || res["reason"] != tc.reason || !strings.Contains(fix, tc.fix) {
				t.Fatalf("exit = %d, result = %v", ExitCode(err), res)
			}
		})
	}
}

func TestTaskWaitUntilDoneTimeoutAdvisesAWholeCommand(t *testing.T) {
	doneTaskDaemon(t, `{"id":"t1","state":"running"}`, "", "", "")

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-orch:t1", "--until", "done", "--timeout", "10s", "--json")
	if got := ExitCode(err); got != 4 {
		t.Fatalf("exit = %d (%v), want 4", got, err)
	}
	if fix := taskJSON(t, out).Fix; !strings.Contains(fix, "`ao task wait repo-orch:t1 --until done`") {
		t.Fatalf("fix = %q, want --until done inside the command", fix)
	}
}

// A task id whose turn is not in the session fails at once as not found,
// without the sign-in hint that would invite a resend.
func TestTaskWaitUnknownTurnFailsWithoutSignInHint(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, `{"turns":[{"id":"t1","state":"completed"}]}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", " repo-orchestrator : t-typo ", "--json")
	if got := ExitCode(err); got != 1 {
		t.Fatalf("exit = %d (%v), want 1", got, err)
	}
	res := decodeTaskResult(t, out)
	if res["taskId"] != "repo-orchestrator:t-typo" || !strings.Contains(res["reason"].(string), "not in session repo-orchestrator's history") || strings.Contains(res["fix"].(string), "auth login") {
		t.Fatalf("result = %v", res)
	}
}

// An interrupted wait prints the task id with exit 4 (submitted, do not start
// it again), not exit 1.
func TestTaskInterruptedWaitExitsFour(t *testing.T) {
	err := (&commandContext{}).writeTaskResult(NewRootCommand(Deps{}), interruptedTask(taskID{session: "repo-1"}, taskResult{Status: taskStatusRunning}), true)
	if got := ExitCode(err); got != 4 {
		t.Fatalf("exit = %d (%v), want 4", got, err)
	}
}

// The unsupported-agent fix matches the path: --agent is only valid with
// --worker, so the orchestrator path points at the project settings.
func TestTaskUnsupportedAgentFixMatchesThePath(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("POST /api/v1/agents/claude-code/probe", 200, `{"agent":{"id":"claude-code"},"supported":false,"installed":false}`)
	// Orchestrator path, project worker agent unsupported: name that setting.
	out, _, _ := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--json")
	if fix := decodeTaskResult(t, out)["fix"].(string); !strings.Contains(fix, "ao project set-config repo --worker-agent <agent>") {
		t.Fatalf("orchestrator path fix = %q", fix)
	}
	// Worker path with --agent: fix the flag.
	out, _, _ = executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--worker", "--agent", "claude-code", "--json")
	if fix := decodeTaskResult(t, out)["fix"].(string); !strings.Contains(fix, "--worker --agent <agent>") {
		t.Fatalf("worker --agent fix = %q", fix)
	}
	// Worker path without --agent: the agent came from the project setting.
	out, _, _ = executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--worker", "--json")
	if fix := decodeTaskResult(t, out)["fix"].(string); !strings.Contains(fix, "set-config repo --worker-agent <agent>") {
		t.Fatalf("worker setting fix = %q", fix)
	}

	// Orchestrator path, the running orchestrator's agent unsupported: name
	// the orchestrator setting.
	d.set("GET /api/v1/projects/repo", 200, `{"project":{"id":"repo","path":"/tmp/repo","config":{"worker":{"agent":"codex"},"orchestrator":{"agent":"claude-code"}}}}`)
	d.set("POST /api/v1/agents/codex/probe", 200, `{"agent":{"id":"codex","authStatus":"authorized"},"supported":true,"installed":true}`)
	d.set("POST /api/v1/orchestrators", 201, `{"orchestrator":{"id":"repo-orchestrator","projectId":"repo"}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	out, _, _ = executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--json")
	if fix := decodeTaskResult(t, out)["fix"].(string); !strings.Contains(fix, "set-config repo --orchestrator-agent <agent>") {
		t.Fatalf("orchestrator agent fix = %q", fix)
	}
}

// fakeNowRFC3339 is the fake clock's start (fakeClockDeps) plus d, formatted as
// the daemon formats history turn times.
func fakeNowRFC3339(d time.Duration) string {
	return time.Unix(1_800_000_000, 0).Add(d).UTC().Format(time.RFC3339Nano)
}

// A fast task on a terminal orchestrator that finished between polls reads
// done from the session's recorded history, not "never started".
func TestTaskStartTerminalOrchestratorFastTaskIsDone(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("POST /api/v1/orchestrators", 201, `{"orchestrator":{"id":"repo-1","projectId":"repo"}}`)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	d.set("POST /api/v1/sessions/repo-1/conversation/messages", 409, `{"error":"conflict","code":"SESSION_MODE_MISMATCH","message":"no chat conversation"}`)
	d.set("POST /api/v1/sessions/repo-1/send", 200, `{"ok":true,"sessionId":"repo-1","message":"Reply OK"}`)
	// An older turn from before the brief, then the brief's turn with its reply.
	d.set("GET /api/v1/sessions/repo-1/history", 200, `{"total":2,"offset":0,"turns":[
		{"userRequest":"Reply OK","agentResponse":"OK","at":"`+fakeNowRFC3339(time.Second)+`"},
		{"userRequest":"earlier work","agentResponse":"done earlier","at":"`+fakeNowRFC3339(-time.Hour)+`"}]}`)
	t.Setenv("AO_SESSION_ID", "")

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "Reply OK", "--project", "repo", "--wait", "--json")
	if err != nil {
		t.Fatalf("exit = %d (%v), want 0", ExitCode(err), err)
	}
	res := decodeTaskResult(t, out)
	if res["status"] != "done" || !strings.HasPrefix(res["taskId"].(string), "repo-1:tui-") {
		t.Fatalf("result = %v", res)
	}
	// A later status read of the same task id stays done.
	out, _, err = executeCLI(t, fakeClockDeps(), "task", "status", res["taskId"].(string), "--json")
	if err != nil || decodeTaskResult(t, out)["status"] != "done" {
		t.Fatalf("status after completion: err = %v, out = %s", err, out)
	}
}

// A turn recorded before the brief was sent is not the task: the status
// falls back to the session's activity until the brief's turn appears.
func TestTaskStatusTerminalTaskIgnoresTurnsBeforeTheSend(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	d.set("GET /api/v1/sessions/repo-1/history", 200, `{"total":1,"offset":0,"turns":[
		{"userRequest":"earlier work","agentResponse":"done earlier","at":"`+fakeNowRFC3339(-time.Hour)+`"}]}`)
	id := fmt.Sprintf("repo-1:tui-%d", time.Unix(1_800_000_000, 0).UnixMilli())

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", id, "--json")
	if err != nil {
		t.Fatalf("exit = %d (%v), want 0", ExitCode(err), err)
	}
	if res := decodeTaskResult(t, out); res["status"] != "starting" {
		t.Fatalf("result = %v; an older turn must not count as this task", res)
	}
}

// A --worker task on a terminal session reads done after it finishes, and
// running while its turn is active without a reply.
func TestTaskStatusTerminalWorkerFromHistory(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-2", 200, `{"session":{"id":"repo-2","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"active"}}}`)
	d.set("GET /api/v1/sessions/repo-2/history", 200, `{"total":1,"offset":0,"turns":[{"userRequest":"sleep 20","agentResponse":"","at":"`+fakeNowRFC3339(0)+`"}]}`)
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-2", "--json")
	if err != nil || decodeTaskResult(t, out)["status"] != "running" {
		t.Fatalf("while working: err = %v, out = %s", err, out)
	}

	d.set("GET /api/v1/sessions/repo-2", 200, `{"session":{"id":"repo-2","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	d.set("GET /api/v1/sessions/repo-2/history", 200, `{"total":1,"offset":0,"turns":[{"userRequest":"sleep 20","agentResponse":"slept","at":"`+fakeNowRFC3339(0)+`"}]}`)
	out, _, err = executeCLI(t, fakeClockDeps(), "task", "status", "repo-2", "--json")
	if err != nil || decodeTaskResult(t, out)["status"] != "done" {
		t.Fatalf("after finishing: err = %v, out = %s", err, out)
	}
}

// An orchestrator task's terminal worker is read at its latest recorded turn.
func TestTaskStatusFoldsATerminalWorkersHistory(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, `{"turns":[{"id":"t2","state":"completed"}],"activities":[
		{"id":"a1","turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-3"}}]}`)
	// The worker sits at its prompt so activity cannot decide the result:
	// only which turn is read can.
	d.set("GET /api/v1/sessions/repo-3", 200, `{"session":{"id":"repo-3","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	history := func(latestReply string) string {
		return `{"total":2,"offset":0,"turns":[
		{"userRequest":"follow-up","agentResponse":"` + latestReply + `","at":"` + fakeNowRFC3339(0) + `"},
		{"userRequest":"write tests","agentResponse":"wrote them","at":"` + fakeNowRFC3339(-time.Minute) + `"}]}`
	}
	d.set("GET /api/v1/sessions/repo-3/history", 200, history(""))
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orchestrator:t2", "--json")
	if err != nil || decodeTaskResult(t, out)["status"] != "running" {
		t.Fatalf("latest turn without a reply: err = %v, out = %s (the first turn's reply must not decide)", err, out)
	}

	d.set("GET /api/v1/sessions/repo-3/history", 200, history("fixed"))
	out, _, err = executeCLI(t, fakeClockDeps(), "task", "status", "repo-orchestrator:t2", "--json")
	if err != nil || decodeTaskResult(t, out)["status"] != "done" {
		t.Fatalf("latest turn replied: err = %v, out = %s", err, out)
	}
}

func terminalTaskID() string {
	return fmt.Sprintf("repo-1:tui-%d", time.Unix(1_800_000_000, 0).UnixMilli())
}

// Earlier work recorded just before the send (inside any skew window) is not
// the task's turn.
func TestTaskStatusTerminalTaskIgnoresWorkJustBeforeTheSend(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	d.set("GET /api/v1/sessions/repo-1/history", 200, `{"total":1,"offset":0,"turns":[
		{"userRequest":"earlier work","agentResponse":"done earlier","at":"`+fakeNowRFC3339(-time.Second)+`"}]}`)
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", terminalTaskID(), "--json")
	if err != nil || decodeTaskResult(t, out)["status"] == "done" {
		t.Fatalf("err = %v, out = %s; work from 1 s before the send must not confirm the task", err, out)
	}
}

// A terminal task whose turn is older than the newest history page is found by
// paging back to the send boundary, not by taking the oldest loaded turn.
func TestTaskStatusTerminalTaskPagesBackToTheSendBoundary(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"active"}}}`)
	var newest []string
	for k := 0; k < 50; k++ { // 50 later turns, all after the task's turn
		newest = append(newest, `{"userRequest":"later `+strconv.Itoa(k)+`","agentResponse":"","at":"`+fakeNowRFC3339(time.Duration(100-k)*time.Second)+`"}`)
	}
	d.setFunc("GET /api/v1/sessions/repo-1/history", func() (int, string) {
		d.mu.Lock()
		query := d.lastQuery
		d.mu.Unlock()
		if query == "offset=50&limit=50" {
			return 200, `{"total":52,"offset":50,"turns":[
				{"userRequest":"the task","agentResponse":"finished","at":"` + fakeNowRFC3339(time.Second) + `"},
				{"userRequest":"before","agentResponse":"old","at":"` + fakeNowRFC3339(-time.Hour) + `"}]}`
		}
		return 200, `{"total":52,"offset":0,"turns":[` + strings.Join(newest, ",") + `]}`
	})
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", terminalTaskID(), "--json")
	if err != nil || decodeTaskResult(t, out)["status"] != "done" {
		t.Fatalf("err = %v, out = %s; want the task's own (finished) turn, found by paging back", err, out)
	}
	// The older page must actually be read (skipping it would still read done,
	// because later turns exist).
	if !d.saw("GET /api/v1/sessions/repo-1/history") || !slices.Contains(d.queries(), "offset=50&limit=50") {
		t.Fatalf("queries = %v; want the older page offset=50&limit=50", d.queries())
	}
}

// A failed read of a worker's oldest turn is a read failure, never a
// substitution of a later turn.
func TestTaskStatusTerminalWorkerOldestTurnReadFailure(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-2", 200, `{"session":{"id":"repo-2","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	d.setFunc("GET /api/v1/sessions/repo-2/history", func() (int, string) {
		d.mu.Lock()
		query := d.lastQuery
		d.mu.Unlock()
		if query == "offset=50&limit=1" {
			return 503, `{"error":"unavailable","code":"TEMPORARY","message":"try again"}`
		}
		return 200, `{"total":51,"offset":0,"turns":[{"userRequest":"later","agentResponse":"done later","at":"` + fakeNowRFC3339(0) + `"}]}`
	})
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-2", "--json")
	if got := ExitCode(err); got != 1 {
		t.Fatalf("exit = %d (%v), want 1", got, err)
	}
	if res := decodeTaskResult(t, out); !strings.Contains(res["reason"].(string), "read history of repo-2") {
		t.Fatalf("result = %v", res)
	}
}

// A recorded reply settles the turn whatever the session does next; without a
// reply, blocked is needs_input and exited is a failure.
func TestTaskStatusTerminalReplyAndActivityPrecedence(t *testing.T) {
	cases := []struct {
		activity, reply, want string
	}{
		{"blocked", "finished", "done"},
		{"active", "finished", "done"},
		{"blocked", "", "needs_input"},
		{"exited", "", "failed"},
	}
	for _, tc := range cases {
		t.Run(tc.activity+"/"+tc.want, func(t *testing.T) {
			d := newTaskDaemon(t)
			d.set("GET /api/v1/sessions/repo-2", 200, `{"session":{"id":"repo-2","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"`+tc.activity+`"}}}`)
			d.set("GET /api/v1/sessions/repo-2/history", 200, `{"total":1,"offset":0,"turns":[{"userRequest":"task","agentResponse":"`+tc.reply+`","at":"`+fakeNowRFC3339(0)+`"}]}`)
			out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-2", "--json")
			if res := decodeTaskResult(t, out); res["status"] != tc.want {
				t.Fatalf("result = %v, want %s", res, tc.want)
			}
		})
	}
}

// A terminal orchestrator's done names its limit: the workers it started are
// not in its history.
func TestTaskStatusTerminalOrchestratorDoneMentionsWorkers(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	d.set("GET /api/v1/sessions/repo-1/history", 200, `{"total":1,"offset":0,"turns":[{"userRequest":"task","agentResponse":"spawned a worker","at":"`+fakeNowRFC3339(time.Second)+`"}]}`)
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", terminalTaskID(), "--json")
	if err != nil {
		t.Fatalf("exit = %d (%v)", ExitCode(err), err)
	}
	if res := decodeTaskResult(t, out); res["status"] != "done" || !strings.Contains(res["reason"].(string), "does not report the workers it started") {
		t.Fatalf("result = %v", res)
	}
}

// A wait in which no status read ever succeeded says the state is unknown,
// not that the task has not started.
func TestTaskWaitTimeoutWithNoSuccessfulReadSaysUnknown(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-1", 503, `{"error":"unavailable","code":"TEMPORARY","message":"try again"}`)
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-1", "--timeout", "5s", "--json")
	if got := ExitCode(err); got != 4 {
		t.Fatalf("exit = %d (%v), want 4", got, err)
	}
	if res := decodeTaskResult(t, out); !strings.Contains(res["reason"].(string), "state could not be confirmed") || strings.Contains(res["reason"].(string), "has not started") {
		t.Fatalf("result = %v", res)
	}
}

// A cancel that lands after the last poll is an interrupted wait, not a
// workspace-setup timeout.
func TestTaskWaitCancelAfterTheLastPollIsInterrupted(t *testing.T) {
	d := newTaskDaemon(t)
	deps := fakeClockDeps()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	start := deps.Now()
	d.setFunc("GET /api/v1/sessions/repo-1", func() (int, string) {
		if deps.Now().Sub(start) >= 4*time.Second {
			cancel() // during the final read, after which the deadline is reached
		}
		return 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"provisioning"}}`
	})
	c := &commandContext{deps: deps.withDefaults()}
	res := c.waitTask(ctx, taskResult{TaskID: "repo-1"}, 5*time.Second, false)
	if !res.waitInterrupted || strings.Contains(res.Reason, "workspace setup had not finished") {
		t.Fatalf("result = %+v; want an interrupted wait", res)
	}
}

func fingerprintedTaskID(brief string) taskID {
	return taskID{session: "repo-1", turn: fmt.Sprintf("tui-%d-%d-%s", time.Unix(1_800_000_000, 0).UnixMilli(), len(brief), briefHash(brief))}
}

// The terminal task's turn is the brief's own turn: other work recorded after
// the send is skipped, and a sender header before the brief still matches.
func TestSelectTerminalTaskTurnMatchesTheBrief(t *testing.T) {
	since := time.Unix(1_800_000_000, 0)
	turn := func(req string, d time.Duration) domain.HandoffTurn {
		return domain.HandoffTurn{UserRequest: req, At: since.Add(d)}
	}
	turns := []domain.HandoffTurn{
		turn("Reply OK", -time.Second),                                    // same text, before the send
		turn("<task-notification>other</task-notification>", time.Second), // unrelated, after
		turn("[from repo-9]\nReply OK", 2*time.Second),                    // the brief, with a sender header
	}
	if got := selectTerminalTaskTurn(turns, fingerprintedTaskID("Reply OK"), since); got != 2 {
		t.Fatalf("selected turn %d, want 2 (the brief's own turn)", got)
	}
	if got := selectTerminalTaskTurn(turns[:2], fingerprintedTaskID("Reply OK"), since); got != -1 {
		t.Fatalf("selected turn %d, want -1 while the brief's turn is not recorded", got)
	}
	if got := selectTerminalTaskTurn(turns, fingerprintedTaskID("Something else"), since); got != -1 {
		t.Fatalf("selected turn %d for an unrelated brief, want -1", got)
	}
}

// A worker read as done can get follow-up work before the pass ends; done is
// reported only when a second read agrees.
func TestTaskStatusFoldRechecksWorkersBeforeDone(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, `{"turns":[{"id":"t2","state":"completed"}],"activities":[
		{"id":"a1","turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-3"}}]}`)
	d.set("GET /api/v1/sessions/repo-3", 200, `{"session":{"id":"repo-3","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	reads := 0
	d.setFunc("GET /api/v1/sessions/repo-3/conversation", func() (int, string) {
		d.mu.Lock()
		reads++
		n := reads
		d.mu.Unlock()
		if n == 1 {
			return 200, `{"turns":[{"id":"w1","state":"completed"}]}`
		}
		return 200, `{"turns":[{"id":"w1","state":"completed"},{"id":"w2","state":"running"}]}`
	})
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orchestrator:t2", "--json")
	if err != nil {
		t.Fatalf("exit = %d (%v)", ExitCode(err), err)
	}
	if res := decodeTaskResult(t, out); res["status"] != "running" || !strings.Contains(res["reason"].(string), "repo-3 (running)") {
		t.Fatalf("result = %v; want running once the recheck sees follow-up work", res)
	}
}

// History that grows between the page read and the oldest-turn read is
// unresolved, not a later turn taken for the first.
func TestTaskStatusTerminalWorkerHistoryGrowthIsUnresolved(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-2", 200, `{"session":{"id":"repo-2","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	d.setFunc("GET /api/v1/sessions/repo-2/history", func() (int, string) {
		d.mu.Lock()
		query := d.lastQuery
		d.mu.Unlock()
		if query == "offset=50&limit=1" {
			return 200, `{"total":52,"offset":50,"turns":[{"userRequest":"second","agentResponse":"done","at":"` + fakeNowRFC3339(0) + `"}]}`
		}
		return 200, `{"total":51,"offset":0,"turns":[{"userRequest":"later","agentResponse":"done later","at":"` + fakeNowRFC3339(time.Hour) + `"}]}`
	})
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-2", "--json")
	if err != nil {
		t.Fatalf("exit = %d (%v)", ExitCode(err), err)
	}
	if res := decodeTaskResult(t, out); res["status"] != "starting" || !strings.Contains(res["reason"].(string), "could not be located") {
		t.Fatalf("result = %v", res)
	}
}

// A start whose first status read failed synthesizes "starting"; if every
// later read fails too, the wait says the state could not be confirmed.
func TestTaskStartWaitAllReadsFailedSaysUnknown(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("POST /api/v1/orchestrators/delegate", 202, `{"ok":true,"workerId":"repo-1"}`)
	d.set("GET /api/v1/sessions/repo-1", 503, `{"error":"unavailable","code":"TEMPORARY","message":"try again"}`)
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--worker", "--wait", "--timeout", "5s", "--json")
	if got := ExitCode(err); got != 4 {
		t.Fatalf("exit = %d (%v), want 4", got, err)
	}
	res := decodeTaskResult(t, out)
	if res["taskId"] != "repo-1" || !strings.Contains(res["reason"].(string), "state could not be confirmed") {
		t.Fatalf("result = %v", res)
	}
}

func TestTaskStartKeepsTheSessionReadBeforeAFailedStatusRead(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("POST /api/v1/orchestrators", 201, `{"orchestrator":{"id":"repo-1","projectId":"repo"}}`)
	d.set("POST /api/v1/sessions/repo-1/conversation/messages", 202, `{"turnId":"t1","state":"queued"}`)
	for _, args := range [][]string{{"--json"}, {"--wait", "--timeout", "5s", "--json"}} {
		reads := 0
		d.setFunc("GET /api/v1/sessions/repo-1", func() (int, string) {
			if reads++; reads == 1 {
				return 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"ready"}}`
			}
			return 503, `{"error":"unavailable","code":"TEMPORARY","message":"try again"}`
		})
		out, _, _ := executeCLI(t, fakeClockDeps(), append([]string{"task", "start", "fix calc", "-p", "repo"}, args...)...)
		if res := decodeTaskResult(t, out); res["taskId"] != "repo-1:t1" || !reflect.DeepEqual(res["agent"], map[string]any{"value": "claude-code", "source": ""}) {
			t.Fatalf("%v: result = %v", args, res)
		}
	}

	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"chat","provisionState":"ready"}}`)
	d.set("POST /api/v1/sessions/repo-1/conversation/messages", 400, `{"error":"bad_request","code":"INVALID_REQUEST","message":"refused"}`)
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "-p", "repo", "--json")
	if res := decodeTaskResult(t, out); ExitCode(err) != 1 || res["status"] != "failed" || !reflect.DeepEqual(res["agent"], map[string]any{"value": "claude-code", "source": ""}) {
		t.Fatalf("failed send: exit = %d, result = %v", ExitCode(err), res)
	}
}

func TestTaskStartWaitKeepsTheLatestSessionRead(t *testing.T) {
	pending := `{"session":{"id":"repo-1","harness":"memcode","modelPending":true,"mode":"chat","provisionState":"provisioning"}}`
	resolved := `{"session":{"id":"repo-1","harness":"memcode","model":"mem-1","mode":"chat","provisionState":"ready"}}`
	for _, tc := range []struct {
		name, conv     string
		convCode, gone int
		exit           int
	}{
		{"conversation reads fail until the deadline", `{"error":"unavailable","code":"TEMPORARY","message":"try again"}`, 503, 0, 4},
		{"a later session read fails for good", `{"turns":[{"id":"t1","state":"queued"}]}`, 200, 3, 1},
	} {
		d := newTaskDaemon(t)
		d.set("POST /api/v1/orchestrators/delegate", 202, `{"ok":true,"workerId":"repo-1"}`)
		d.set("GET /api/v1/sessions/repo-1/conversation", tc.convCode, tc.conv)
		reads := 0
		d.setFunc("GET /api/v1/sessions/repo-1", func() (int, string) {
			reads++
			switch {
			case reads == 1:
				return 200, pending
			case tc.gone > 0 && reads >= tc.gone:
				return 404, `{"error":"not_found","code":"SESSION_NOT_FOUND","message":"gone"}`
			}
			return 200, resolved
		})
		out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "-p", "repo", "--worker", "--wait", "--timeout", "5s", "--json")
		if got := ExitCode(err); got != tc.exit {
			t.Fatalf("%s: exit = %d (%v), want %d", tc.name, got, err, tc.exit)
		}
		if res := decodeTaskResult(t, out); !reflect.DeepEqual(res["model"], map[string]any{"value": "mem-1", "source": ""}) {
			t.Fatalf("%s: model = %v, want mem-1 from the last session read", tc.name, res["model"])
		}
	}
}

// A terminal brief matches only the complete recorded request: a request that
// merely contains or extends the brief is other work.
// Ids issued before paste tags were left out of the fingerprint carry the length
// and hash of the brief with them.
func TestTurnCarriesBriefStillMatchesAnIDMadeWithPasteTags(t *testing.T) {
	short := `what does <pasted_content id="x1">this</pasted_content id="x1"> do?`
	long := short + " " + strings.Repeat("read the importer and say what you find. ", 1000) + "then stop"
	for name, brief := range map[string]string{"whole": short, "shortened": long} {
		n, h := len(brief), briefHash(brief)
		recorded := capHookText(brief, maxHookInteractionLen)
		for _, header := range []string{"", "[from repo-9] ", "[from repo-9]\n", "[via ci] "} {
			if request := header + recorded; !turnCarriesBrief(request, n, h) {
				t.Errorf("%s with header %q: the recorded turn no longer matches", name, header)
			}
		}
		if turnCarriesBrief("Do not "+recorded, n, h) {
			t.Errorf("%s: a different request matches", name)
		}
	}
}

func TestTurnCarriesBriefMatchesTheCompleteBrief(t *testing.T) {
	fp := func(brief string) (int, string) { c := canonicalBrief(brief); return len(c), briefHash(c) }
	n, h := fp("Reply OK")
	for _, tc := range []struct {
		request string
		want    bool
	}{
		{"Reply OK", true},
		{"  Reply OK\n", true},
		{"[from repo-9] Reply OK", true},
		{"[from repo-9]\nReply OK", true},
		{"Do not Reply OK", false},
		{"Reply OK please", false},
		{"[from repo-9] Do not Reply OK", false},
		{"[via api-bot] Reply OK", true},
		{"[via api-bot #7] Reply OK", true},
		{"[via api-bot] Do not Reply OK", false},
	} {
		if got := turnCarriesBrief(tc.request, n, h); got != tc.want {
			t.Errorf("turnCarriesBrief(%q) = %v, want %v", tc.request, got, tc.want)
		}
	}

	// Control characters are removed by the daemon before delivery, so the
	// fingerprint is taken over the same text the recorder stores, trimmed
	// after sanitizing.
	n, h = fp("Reply\x07 OK")
	if !turnCarriesBrief("Reply OK", n, h) {
		t.Error("a brief with a control character should match its sanitized record")
	}
	n, h = fp("Reply OK \x07")
	if !turnCarriesBrief(capHookText("Reply OK \x07", maxHookInteractionLen), n, h) {
		t.Error("a brief ending in space and a control character should match its record")
	}

	// A brief longer than the recorder keeps matches the recorder's shortened
	// copy (start, marker, end), but neither a complete request that shares
	// only its start nor a copy that keeps only its start.
	long := strings.Repeat("a", 20000) + " approve"
	n, h = fp(long)
	if !turnCarriesBrief(capHookText(long, maxHookInteractionLen), n, h) {
		t.Error("a long brief should match its truncated record")
	}
	if !turnCarriesBrief(long, n, h) {
		t.Error("a long brief should match its complete record")
	}
	if turnCarriesBrief(strings.Repeat("a", 20000)+" reject!", n, h) {
		t.Error("a complete request sharing only the start must not match")
	}
	if turnCarriesBrief(capHookText(strings.Repeat("a", 20000)+" reject!", maxHookInteractionLen), n, h) {
		t.Error("a truncated request with a different end must not match")
	}
	if turnCarriesBrief(long[:16000], n, h) {
		t.Error("a copy keeping only the start must not match")
	}
	mid := strings.Repeat("a", 1024) + "approve"
	n, h = fp(mid)
	if turnCarriesBrief(strings.Repeat("a", 1024)+"reject!", n, h) {
		t.Error("a same-length request with the same 1 KiB start must not match")
	}
}

// The orchestrator-agent fix says the setting applies to new orchestrators and
// to archive the running one before retrying.
func TestTaskUnsupportedOrchestratorAgentFixSaysReplaceIt(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/projects/repo", 200, `{"project":{"id":"repo","path":"/tmp/repo","config":{"worker":{"agent":"codex"},"orchestrator":{"agent":"claude-code"}}}}`)
	d.set("POST /api/v1/agents/codex/probe", 200, `{"agent":{"id":"codex","authStatus":"authorized"},"supported":true,"installed":true}`)
	d.set("POST /api/v1/agents/claude-code/probe", 200, `{"agent":{"id":"claude-code"},"supported":false,"installed":false}`)
	d.set("POST /api/v1/orchestrators", 201, `{"orchestrator":{"id":"repo-orchestrator","projectId":"repo"}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
	out, _, _ := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--json")
	if fix := decodeTaskResult(t, out)["fix"].(string); !strings.Contains(fix, "applies to new orchestrators only") || !strings.Contains(fix, "ao session kill repo-orchestrator") {
		t.Fatalf("fix = %q", fix)
	}
}

// The second pass is judged like the first: a worker that asks for approval,
// or a current-attempt worker that fails, during the recheck decides the task.
func TestTaskStatusFoldRecheckKeepsNeedsInputAndFailures(t *testing.T) {
	for _, tc := range []struct {
		name, second, wantStatus string
		wantExit                 int
	}{
		{"needs input on the recheck", `{"turns":[{"id":"w1","state":"completed"},{"id":"w2","state":"running"}],"activities":[{"turnId":"w2","activityKind":"approval","status":"pending"}]}`, "needs_input", 3},
		{"failure on the recheck", `{"turns":[{"id":"w1","state":"completed"},{"id":"w2","state":"failed","errorMessage":"tests failed"}]}`, "failed", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newTaskDaemon(t)
			d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
			d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, `{"turns":[{"id":"t2","state":"completed"}],"activities":[
				{"id":"a1","turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-3"}}]}`)
			d.set("GET /api/v1/sessions/repo-3", 200, `{"session":{"id":"repo-3","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"active"}}}`)
			reads := 0
			d.setFunc("GET /api/v1/sessions/repo-3/conversation", func() (int, string) {
				d.mu.Lock()
				reads++
				n := reads
				d.mu.Unlock()
				if n == 1 {
					return 200, `{"turns":[{"id":"w1","state":"completed"}]}`
				}
				return 200, tc.second
			})
			out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orchestrator:t2", "--json")
			if got := ExitCode(err); got != tc.wantExit {
				t.Fatalf("exit = %d (%v), want %d", got, err, tc.wantExit)
			}
			if res := decodeTaskResult(t, out); res["status"] != tc.wantStatus {
				t.Fatalf("result = %v", res)
			}
		})
	}
}

// A terminal turn that ended on an error (a usage limit, a failed request)
// records no reply and leaves the agent at its prompt. Once the session has
// sat there past the settle time, the task asks for a person instead of
// reading running forever, and never invites a resend.
func TestTaskStatusTerminalTurnStoppedWithoutReplyNeedsAPerson(t *testing.T) {
	session := func(state string, lastActivity time.Duration) string {
		return `{"session":{"id":"repo-2","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"` + state + `","lastActivityAt":"` + fakeNowRFC3339(lastActivity) + `"}}}`
	}
	history := `{"total":1,"offset":0,"turns":[{"userRequest":"Reply OK","agentResponse":"","at":"` + fakeNowRFC3339(-2*time.Minute) + `"}]}`
	cases := []struct {
		name         string
		state        string
		lastActivity time.Duration
		want         string
	}{
		{"idle past the settle time", "idle", -time.Minute, "needs_input"},
		{"waiting for input past the settle time", "waiting_input", -time.Minute, "needs_input"},
		{"idle only just now: the reply may still be on its way", "idle", -5 * time.Second, "starting"},
		{"idle since before the turn: not this turn's stop", "idle", -3 * time.Minute, "running"},
		{"still working", "active", -time.Minute, "running"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newTaskDaemon(t)
			d.set("GET /api/v1/sessions/repo-2", 200, session(tc.state, tc.lastActivity))
			d.set("GET /api/v1/sessions/repo-2/history", 200, history)
			out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-2", "--json")
			res := decodeTaskResult(t, out)
			if res["status"] != tc.want {
				t.Fatalf("status = %v, want %s (err %v, out %s)", res["status"], tc.want, err, out)
			}
			if tc.want != "needs_input" {
				return
			}
			if ExitCode(err) != 3 {
				t.Fatalf("exit = %d, want 3", ExitCode(err))
			}
			reason, _ := res["reason"].(string)
			fix, _ := res["fix"].(string)
			if !strings.Contains(reason, "before you start it again") || !strings.Contains(fix, "ao session get repo-2") ||
				!strings.Contains(reason, "stopped (for example with Esc)") || !strings.Contains(fix, "`ao task start`") || strings.Contains(fix, "resolve the error") {
				t.Fatalf("reason = %q, fix = %q", reason, fix)
			}
		})
	}
}

// The same holds for an orchestrator's terminal brief, and `wait` returns as
// soon as it sees the stop instead of running into its timeout.
func TestTaskWaitTerminalOrchestratorStoppedWithoutReplyReturnsAtOnce(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"idle","lastActivityAt":"`+fakeNowRFC3339(-time.Minute)+`"}}}`)
	d.set("GET /api/v1/sessions/repo-1/history", 200, `{"total":1,"offset":0,"turns":[
		{"userRequest":"Reply OK","agentResponse":"","at":"`+fakeNowRFC3339(-90*time.Second)+`"}]}`)
	id := fmt.Sprintf("repo-1:tui-%d", time.Unix(1_800_000_000, 0).Add(-2*time.Minute).UnixMilli())

	deps := fakeClockDeps()
	start := deps.Now()
	out, _, err := executeCLI(t, deps, "task", "wait", id, "--json")
	if ExitCode(err) != 3 {
		t.Fatalf("exit = %d (%v), want 3; out = %s", ExitCode(err), err, out)
	}
	if res := decodeTaskResult(t, out); res["status"] != "needs_input" {
		t.Fatalf("result = %v", res)
	}
	if waited := deps.Now().Sub(start); waited > 10*time.Second {
		t.Fatalf("wait took %s on the fake clock; it should return on the first read", waited)
	}
}

// A terminal brief whose turn recorded no reply stays needs_input after the
// session records later work: the later turn is not proof the task was done.
// A brief that did reply is done whatever came after it.
func TestTaskStatusTerminalNoReplyTurnFollowedByLaterWork(t *testing.T) {
	briefAt := time.Unix(1_800_000_000, 0).Add(-2 * time.Minute)
	orchestratorID := fmt.Sprintf("repo-1:tui-%d", briefAt.Add(-time.Second).UnixMilli())
	cases := []struct {
		name, session, id, briefReply, want string
	}{
		{"worker, brief without a reply", "repo-2", "repo-2", "", "needs_input"},
		{"worker, brief replied", "repo-2", "repo-2", "done it", "done"},
		{"terminal orchestrator, brief without a reply", "repo-1", orchestratorID, "", "needs_input"},
		{"terminal orchestrator, brief replied", "repo-1", orchestratorID, "spawned a worker", "done"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := newTaskDaemon(t)
			d.set("GET /api/v1/sessions/"+tc.session, 200, `{"session":{"id":"`+tc.session+`","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"waiting_input","lastActivityAt":"`+fakeNowRFC3339(-10*time.Second)+`"}}}`)
			d.set("GET /api/v1/sessions/"+tc.session+"/history", 200, `{"total":2,"offset":0,"turns":[
				{"userRequest":"continue","agentResponse":"carried on","at":"`+fakeNowRFC3339(-time.Minute)+`"},
				{"userRequest":"Reply OK","agentResponse":"`+tc.briefReply+`","at":"`+fakeNowRFC3339(-2*time.Minute)+`"}]}`)
			out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", tc.id, "--json")
			res := decodeTaskResult(t, out)
			if res["status"] != tc.want {
				t.Fatalf("status = %v, want %s (err %v, out %s)", res["status"], tc.want, err, out)
			}
			if tc.want != "needs_input" {
				return
			}
			if ExitCode(err) != 3 {
				t.Fatalf("exit = %d, want 3", ExitCode(err))
			}
			reason, _ := res["reason"].(string)
			fix, _ := res["fix"].(string)
			if !strings.Contains(reason, "before you start it again") || !strings.Contains(fix, "ao session get "+tc.session) {
				t.Fatalf("reason = %q, fix = %q", reason, fix)
			}
		})
	}
}

// A wait that begins while the agent has only just gone back to its prompt
// without a reply does not confirm the task as started from that: it keeps
// polling, and returns needs_input once the stop has settled.
func TestTaskWaitTerminalStopWithinSettleIsNotConfirmedAsStarted(t *testing.T) {
	d := newTaskDaemon(t)
	deps := fakeClockDeps()
	stoppedAt := deps.Now().Add(-2 * time.Second)
	d.setFunc("GET /api/v1/sessions/repo-2", func() (int, string) {
		return 200, `{"session":{"id":"repo-2","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"idle","lastActivityAt":"` + stoppedAt.UTC().Format(time.RFC3339Nano) + `"}}}`
	})
	d.set("GET /api/v1/sessions/repo-2/history", 200, `{"total":1,"offset":0,"turns":[{"userRequest":"Reply OK","agentResponse":"","at":"`+fakeNowRFC3339(-10*time.Second)+`"}]}`)
	start := deps.Now()
	out, _, err := executeCLI(t, deps, "task", "wait", "repo-2", "--json")
	if ExitCode(err) != 3 {
		t.Fatalf("exit = %d (%v), want 3; out = %s", ExitCode(err), err, out)
	}
	if res := decodeTaskResult(t, out); res["status"] != "needs_input" {
		t.Fatalf("result = %v", res)
	}
	// The stop settles 20 seconds after the agent went back to its prompt,
	// not after taskTerminalNoReplySettle, so a change to that constant is
	// caught here.
	settled := stoppedAt.Add(20 * time.Second)
	if deps.Now().Before(settled) {
		t.Fatalf("returned after %s, %s before the stop settled", deps.Now().Sub(start), settled.Sub(deps.Now()))
	}
	// Nor late: the first poll at or after the threshold returns.
	if late := deps.Now().Sub(settled); late >= taskPollInterval {
		t.Fatalf("returned %s after the stop settled; want the first poll after it (< %s)", late, taskPollInterval)
	}
}

// The no-reply stop settles exactly 20 seconds after the agent went back to
// its prompt: just before, the task still reads starting; at 20 seconds it
// reads needs_input.
func TestTaskStatusTerminalStopSettlesAtTwentySeconds(t *testing.T) {
	for _, tc := range []struct {
		since time.Duration
		want  string
	}{
		{20*time.Second - time.Millisecond, "starting"},
		{20 * time.Second, "needs_input"},
	} {
		d := newTaskDaemon(t)
		d.set("GET /api/v1/sessions/repo-2", 200, `{"session":{"id":"repo-2","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"idle","lastActivityAt":"`+fakeNowRFC3339(-tc.since)+`"}}}`)
		d.set("GET /api/v1/sessions/repo-2/history", 200, `{"total":1,"offset":0,"turns":[{"userRequest":"Reply OK","agentResponse":"","at":"`+fakeNowRFC3339(-time.Minute)+`"}]}`)
		out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-2", "--json")
		if got := decodeTaskResult(t, out)["status"]; got != tc.want {
			t.Fatalf("stopped %s ago: status = %v, want %s", tc.since, got, tc.want)
		}
	}
}

// A wait that times out while the stop is still settling says so.
func TestTaskWaitTerminalStopWithinSettleTimeoutNamesIt(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-2", 200, `{"session":{"id":"repo-2","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"idle","lastActivityAt":"`+fakeNowRFC3339(-time.Second)+`"}}}`)
	d.set("GET /api/v1/sessions/repo-2/history", 200, `{"total":1,"offset":0,"turns":[{"userRequest":"Reply OK","agentResponse":"","at":"`+fakeNowRFC3339(-10*time.Second)+`"}]}`)
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-2", "--timeout", "10s", "--json")
	if ExitCode(err) != 4 {
		t.Fatalf("exit = %d (%v), want 4; out = %s", ExitCode(err), err, out)
	}
	if res := decodeTaskResult(t, out); !strings.Contains(res["reason"].(string), "without a recorded reply") || !strings.Contains(res["reason"].(string), "may have been stopped") {
		t.Fatalf("result = %v", res)
	}
}

// A tracked terminal worker that stopped without a reply keeps its own
// recovery in the orchestrator task's result: there is no request to answer.
func TestTaskStatusWorkerStoppedWithoutReplyKeepsItsRecovery(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, `{"turns":[{"id":"t2","state":"completed"}],"activities":[
		{"id":"a1","turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-3"}}]}`)
	d.set("GET /api/v1/sessions/repo-3", 200, `{"session":{"id":"repo-3","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"idle","lastActivityAt":"`+fakeNowRFC3339(-time.Minute)+`"}}}`)
	d.set("GET /api/v1/sessions/repo-3/history", 200, `{"total":1,"offset":0,"turns":[{"userRequest":"write tests","agentResponse":"","at":"`+fakeNowRFC3339(-2*time.Minute)+`"}]}`)
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orchestrator:t2", "--json")
	if ExitCode(err) != 3 {
		t.Fatalf("exit = %d (%v), want 3", ExitCode(err), err)
	}
	res := decodeTaskResult(t, out)
	reason, _ := res["reason"].(string)
	fix, _ := res["fix"].(string)
	if res["status"] != "needs_input" || !strings.Contains(reason, "worker repo-3: the agent stopped without replying") || strings.Contains(fix, "answer the pending request") ||
		!strings.Contains(fix, "ao session get repo-3") || !strings.Contains(fix, "ao task status repo-orchestrator:t2") {
		t.Fatalf("result = %v", res)
	}

	// A worker with a real pending approval still says to answer it.
	d.set("GET /api/v1/sessions/repo-3", 200, `{"session":{"id":"repo-3","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"blocked"}}}`)
	out, _, _ = executeCLI(t, fakeClockDeps(), "task", "status", "repo-orchestrator:t2", "--json")
	if fix, _ := decodeTaskResult(t, out)["fix"].(string); !strings.Contains(fix, "answer the pending request in session repo-3") {
		t.Fatalf("approval fix = %q", fix)
	}
}

// selectTerminalTaskTurn picks the brief's own turn. Complete records are told
// apart by their whole text even when two briefs of the same length share a
// long preamble. Shortened records that match but differ from each other
// cannot be told apart, so none is chosen; the same brief recorded twice is
// not ambiguous.
func TestSelectTerminalTaskTurnPrefersTheBriefsOwnTurn(t *testing.T) {
	since := time.Unix(1_800_000_000, 0)
	idFor := func(brief string) taskID {
		c := canonicalBrief(brief)
		return taskID{session: "repo-1", turn: fmt.Sprintf("%s%d-%d-%s", terminalTaskTurnPrefix, since.UnixMilli(), len(c), briefHash(c))}
	}
	turns := func(requests ...string) []domain.HandoffTurn {
		out := make([]domain.HandoffTurn, len(requests))
		for i, r := range requests {
			out[i] = domain.HandoffTurn{UserRequest: r, At: since.Add(time.Duration(i+1) * time.Second)}
		}
		return out
	}

	preamble := strings.Repeat("p", 1500)
	ours, other := preamble+" approve", preamble+" reject!"
	if got := selectTerminalTaskTurn(turns(other, ours), idFor(ours), since); got != 1 {
		t.Fatalf("complete records: turn = %d, want 1 (the brief's own)", got)
	}

	// Same length, same first and last KiB, different middle: once the
	// recorder shortens both, only their middles (now cut) differ.
	// The recorder keeps about 8 KiB of each end, more than the fingerprint
	// hashes, so the copies differ inside what it keeps.
	edge := strings.Repeat("e", 2000)
	longOurs := edge + strings.Repeat("x", 20000) + edge
	longOther := edge + strings.Repeat("x", 3000) + strings.Repeat("y", 14000) + strings.Repeat("x", 3000) + edge
	cut := func(s string) string { return capHookText(s, maxHookInteractionLen) }
	if len(longOther) != len(longOurs) || cut(longOurs) == cut(longOther) {
		t.Fatalf("fixture: len %d vs %d, copies equal %v", len(longOther), len(longOurs), cut(longOurs) == cut(longOther))
	}
	if !turnCarriesBrief(cut(longOther), len(longOurs), briefHash(longOurs)) {
		t.Fatal("fixture: the other brief's shortened copy should match the fingerprint")
	}
	if got := selectTerminalTaskTurn(turns(cut(longOther), cut(longOurs)), idFor(longOurs), since); got != -1 {
		t.Fatalf("ambiguous shortened records: turn = %d, want -1 (unconfirmed)", got)
	}
	if got := selectTerminalTaskTurn(turns("other work", cut(longOurs), cut(longOurs)), idFor(longOurs), since); got != 1 {
		t.Fatalf("the same brief recorded twice: turn = %d, want 1", got)
	}
	// A complete record is the brief itself: shortened matches before it
	// that disagree with its text were another brief, so it wins over them.
	if got := selectTerminalTaskTurn(turns(cut(longOther), longOurs), idFor(longOurs), since); got != 1 {
		t.Fatalf("other brief's shortened match then complete record: turn = %d, want 1", got)
	}
	// The first record of the brief wins: a shortened record that agrees
	// with the complete one is the same brief, recorded earlier.
	if got := selectTerminalTaskTurn(turns(cut(longOther), cut(longOurs), longOurs), idFor(longOurs), since); got != 1 {
		t.Fatalf("conflicting shortened matches then complete record: turn = %d, want 1 (the brief's first record)", got)
	}
	if got := selectTerminalTaskTurn(turns(cut(longOurs), longOurs), idFor(longOurs), since); got != 0 {
		t.Fatalf("shortened then complete record of the same brief: turn = %d, want 0", got)
	}
	// A brief just under the recorder's cap: sent with the `ao send` header
	// it is shortened, typed later without it it is complete. The first
	// submission is the task's turn.
	near := strings.Repeat("n", maxHookInteractionLen-4)
	if got := selectTerminalTaskTurn(turns(cut("[from repo-9] "+near), near), idFor(near), since); got != 0 {
		t.Fatalf("header-shortened then complete record: turn = %d, want 0", got)
	}
}

// A wait that starts from a reading of an agent back at its prompt without a
// reply keeps that phase when every later read fails, instead of saying the
// task has not started.
func TestTaskWaitKeepsTheStartReadingsPhaseWhenReadsFail(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-2", 503, `{"error":"unavailable","code":"TEMPORARY","message":"try again"}`)
	c := &commandContext{deps: fakeClockDeps().withDefaults()}
	res := c.waitTask(context.Background(), taskResult{
		TaskID: "repo-2", SessionIDs: []string{"repo-2"}, Status: taskStatusStarting,
		Reason: "the agent is back at its prompt and its reply to the task has not been recorded yet (terminal session)",
		phase:  taskPhaseTerminalStopped,
	}, 10*time.Second, false)
	if !res.waitTimedOut || !strings.Contains(res.Reason, "without a recorded reply") || strings.Contains(res.Reason, "has not started yet") {
		t.Fatalf("result = %+v", res)
	}
}

// When one worker asks for approval and another stopped without a reply, the
// result names only the first as waiting for an answer and keeps the
// second's own recovery, whichever is read first.
func TestTaskStatusApprovalAndStoppedWorkersEachKeepTheirInstructions(t *testing.T) {
	for _, order := range [][2]string{{"repo-3", "repo-4"}, {"repo-4", "repo-3"}} {
		t.Run(order[0]+" first", func(t *testing.T) {
			d := newTaskDaemon(t)
			d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
			d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, `{"turns":[{"id":"t2","state":"completed"}],"activities":[
				{"id":"a1","turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"`+order[0]+`"}},
				{"id":"a2","turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"`+order[1]+`"}}]}`)
			// repo-3 waits for approval; repo-4 stopped without a reply.
			d.set("GET /api/v1/sessions/repo-3", 200, `{"session":{"id":"repo-3","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"blocked"}}}`)
			d.set("GET /api/v1/sessions/repo-3/history", 200, `{"total":1,"offset":0,"turns":[{"userRequest":"write tests","agentResponse":"","at":"`+fakeNowRFC3339(-2*time.Minute)+`"}]}`)
			d.set("GET /api/v1/sessions/repo-4", 200, `{"session":{"id":"repo-4","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"idle","lastActivityAt":"`+fakeNowRFC3339(-time.Minute)+`"}}}`)
			d.set("GET /api/v1/sessions/repo-4/history", 200, `{"total":1,"offset":0,"turns":[{"userRequest":"write docs","agentResponse":"","at":"`+fakeNowRFC3339(-2*time.Minute)+`"}]}`)
			out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orchestrator:t2", "--json")
			if ExitCode(err) != 3 {
				t.Fatalf("exit = %d (%v), want 3", ExitCode(err), err)
			}
			res := decodeTaskResult(t, out)
			reason, _ := res["reason"].(string)
			fix, _ := res["fix"].(string)
			if !strings.Contains(reason, "worker repo-3 is waiting for your answer or approval") || strings.Contains(reason, "repo-4 is waiting") ||
				!strings.Contains(reason, "worker repo-4: the agent stopped without replying") {
				t.Fatalf("reason = %q", reason)
			}
			if !strings.Contains(fix, "answer the pending request in session repo-3") || !strings.Contains(fix, "for worker repo-4, check the session with `ao session get repo-4`") {
				t.Fatalf("fix = %q", fix)
			}
		})
	}
}

// Several workers with pending requests are all named in the fix, so each is
// answered before the task can go on.
func TestTaskStatusSeveralWorkersAskingAreAllNamedInTheFix(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-orchestrator", 200, `{"session":{"id":"repo-orchestrator","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"waiting_input"}}}`)
	d.set("GET /api/v1/sessions/repo-orchestrator/conversation", 200, `{"turns":[{"id":"t2","state":"completed"}],"activities":[
		{"id":"a1","turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-3"}},
		{"id":"a2","turnId":"t2","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-4"}}]}`)
	for _, w := range []string{"repo-3", "repo-4"} {
		d.set("GET /api/v1/sessions/"+w, 200, `{"session":{"id":"`+w+`","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"blocked"}}}`)
		d.set("GET /api/v1/sessions/"+w+"/history", 200, `{"total":1,"offset":0,"turns":[{"userRequest":"write tests","agentResponse":"","at":"`+fakeNowRFC3339(-2*time.Minute)+`"}]}`)
	}
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orchestrator:t2", "--json")
	if ExitCode(err) != 3 {
		t.Fatalf("exit = %d (%v), want 3", ExitCode(err), err)
	}
	fix, _ := decodeTaskResult(t, out)["fix"].(string)
	if !strings.Contains(fix, "repo-3") || !strings.Contains(fix, "repo-4") || !strings.Contains(fix, "ao task wait repo-orchestrator:t2") {
		t.Fatalf("fix = %q, want both sessions named before the wait", fix)
	}
}

// A brief whose kept start contains the marker text itself still matches its
// shortened record: the recorder's own cut is not the first marker.
func TestShortenedRecordAgreesWithMarkerTextInTheBrief(t *testing.T) {
	brief := "Plan:" + recorderTruncationMarker + strings.Repeat("x", maxHookInteractionLen) + "the end"
	record := capHookText(brief, maxHookInteractionLen)
	if strings.Count(record, recorderTruncationMarker) < 2 {
		t.Fatalf("record should keep the brief's marker text and add its own; got %d", strings.Count(record, recorderTruncationMarker))
	}
	if !shortenedRecordAgrees(record, brief) {
		t.Fatal("the brief's own shortened record does not agree with it")
	}
	if shortenedRecordAgrees(record, brief+" and more") {
		t.Fatal("a different brief agrees with the record")
	}
}

func TestTaskStartPrintsWhatItPicked(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/projects/repo", 200, `{"project":{"id":"repo","path":"/tmp/repo","config":{"agentConfig":{"effort":"high"},"worker":{"agent":"claude-code","agentConfig":{"model":"opus"}}}}}`)
	d.set("POST /api/v1/orchestrators/delegate", 202, `{"ok":true,"workerId":"repo-1"}`)
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","model":"opus","effort":"high","mode":"chat","provisionState":"provisioning"}}`)

	out, _, err := executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--worker")
	if err != nil {
		t.Fatalf("exit = %d: %v", ExitCode(err), err)
	}
	want := "  sessions: repo-1\n  agent: claude-code (project worker agent)\n  model: opus (project worker model)\n  effort: high (project effort)\n"
	if !strings.HasSuffix(out, want) {
		t.Fatalf("stdout = %q, want suffix %q", out, want)
	}
	if n := strings.Count(strings.Join(d.requests, "\n"), "GET /api/v1/sessions/repo-1"); n != 1 {
		t.Fatalf("session read %d times, want 1", n)
	}

	reads := 0
	d.setFunc("GET /api/v1/sessions/repo-1", func() (int, string) {
		if reads++; reads == 1 {
			return 503, `{"error":"unavailable","code":"UNAVAILABLE","message":"down"}`
		}
		return 200, `{"session":{"id":"repo-1","harness":"claude-code","model":"opus","effort":"high","mode":"chat","provisionState":"provisioning"}}`
	})
	out, _, err = executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "--project", "repo", "--worker", "--wait", "--timeout", "5s")
	if ExitCode(err) != 4 || !strings.Contains(out, want) {
		t.Fatalf("exit = %d (%v), stdout = %q, want exit 4 and %q", ExitCode(err), err, out, want)
	}
	d.set("GET /api/v1/sessions/repo-1", 200, `{"session":{"id":"repo-1","harness":"claude-code","model":"opus","effort":"high","mode":"chat","provisionState":"provisioning"}}`)

	out, _, err = executeCLI(t, fakeClockDeps(), "task", "start", "fix calc", "-p", "repo", "--worker", "--json")
	if err != nil {
		t.Fatalf("exit = %d: %v", ExitCode(err), err)
	}
	res := decodeTaskResult(t, out)
	wantPicks := map[string]any{
		"agent":  map[string]any{"value": "claude-code", "source": "project worker agent"},
		"model":  map[string]any{"value": "opus", "source": "project worker model"},
		"effort": map[string]any{"value": "high", "source": "project effort"},
	}
	for k, want := range wantPicks {
		if !reflect.DeepEqual(res[k], want) {
			t.Errorf("JSON %s = %v, want %v", k, res[k], want)
		}
	}

	cfg := &projectConfig{
		AgentConfig:  agentConfig{Model: "sonnet"},
		Worker:       roleOverride{Agent: "claude-code", AgentConfig: agentConfig{Model: "opus", Effort: "high"}},
		Orchestrator: roleOverride{AgentConfig: agentConfig{Effort: "low"}},
	}
	cases := []struct {
		name string
		sess taskSession
		cfg  *projectConfig
		opts taskStartOptions
		want []string
	}{
		{"flag agent skips the worker role's model", taskSession{Harness: "codex", Model: "opus"}, cfg, taskStartOptions{worker: true, agent: "codex"},
			[]string{"agent: codex (--agent)", "model: opus", "effort: agent default"}},
		{"resolved agent differs from the flag", taskSession{Harness: "opencode-v2"}, cfg, taskStartOptions{worker: true, agent: "opencode"},
			[]string{"agent: opencode-v2", "model: agent default", "effort: agent default"}},
		{"project model", taskSession{Harness: "codex", Model: "sonnet"}, cfg, taskStartOptions{worker: true, agent: "codex"},
			[]string{"agent: codex (--agent)", "model: sonnet (project model)", "effort: agent default"}},
		{"an orchestrator may predate the settings, so it names no source", taskSession{Harness: "codex", Effort: "low"}, cfg, taskStartOptions{},
			[]string{"agent: codex", "model: agent default", "effort: low"}},
		{"no project config", taskSession{Harness: "codex", Model: "gpt"}, nil, taskStartOptions{},
			[]string{"agent: codex", "model: gpt", "effort: agent default"}},
		{"model still being discovered", taskSession{Harness: "memcode", ModelPending: true}, nil, taskStartOptions{},
			[]string{"agent: memcode", "model: pending", "effort: agent default"}},
	}
	for _, tc := range cases {
		agent, model, effort := taskPicks(tc.sess, tc.cfg, tc.opts)
		if got := []string{"agent: " + agent.String(), "model: " + model.String(), "effort: " + effort.String()}; !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: picks = %q, want %q", tc.name, got, tc.want)
		}
	}
}

const (
	doneOrchestrator = `{"session":{"id":"repo-orch","projectId":"repo","harness":"claude-code","mode":"chat","provisionState":"ready","activity":{"state":"idle"}}}`
	doneWorker       = `{"session":{"id":"repo-w%s","projectId":"repo","harness":"codex","mode":"chat","provisionState":"ready","activity":{"state":"idle"}}}`
	spawnedW1        = `{"turnId":"t1","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-w1"}}`
)

func doneTaskDaemon(t *testing.T, turns, activities, messages, reports string) *taskDaemon {
	t.Helper()
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-orch", 200, doneOrchestrator)
	d.set("GET /api/v1/sessions/repo-orch/conversation", 200, `{"turns":[`+turns+`],"activities":[`+activities+`],"messages":[`+messages+`]}`)
	for _, w := range []string{"1", "2"} {
		d.set("GET /api/v1/sessions/repo-w"+w, 200, strings.ReplaceAll(doneWorker, "%s", w))
		d.set("GET /api/v1/sessions/repo-w"+w+"/conversation", 200, `{"turns":[{"id":"w`+w+`t","state":"completed"}]}`)
	}
	d.setFunc("GET /api/v1/reports", func() (int, string) {
		var all, kept []map[string]any
		if err := json.Unmarshal([]byte("["+reports+"]"), &all); err != nil {
			t.Errorf("reports %q: %v", reports, err)
		}
		q, _ := url.ParseQuery(d.queries()[len(d.queries())-1])
		for _, r := range all {
			if slices.Contains(q["sessionId"], r["sessionId"].(string)) {
				kept = append(kept, r)
			}
		}
		out, _ := json.Marshal(map[string]any{"recordsDeliveredTurn": true, "reports": kept})
		return 200, string(out)
	})
	return d
}

func taskJSON(t *testing.T, out string) taskResult {
	t.Helper()
	var res taskResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("output %q: %v", out, err)
	}
	return res
}

func TestTaskQuestionAboutAWorkersOwnWorker(t *testing.T) {
	const turns = `{"id":"t1","state":"completed"},{"id":"tD","state":"running","startedAt":"2026-12-01T10:00:00Z"}`
	const asking = spawnedW1 + `,{"turnId":"tD","activityKind":"user_input","status":"pending"}`
	const turnless = spawnedW1 + `,{"activityKind":"user_input","status":"pending","createdAt":"2026-12-01T10:00:02Z"}`
	const card = spawnedW1 + `,{"activityKind":"user_input","status":"pending","requestId":"ao-decision:dec_1","createdAt":"2026-12-01T10:00:02Z"}`
	for _, tc := range []struct {
		name, parent, state, turn, activities, want string
	}{
		{"archived parent", "archived", "acknowledged", "tD", asking, taskStatusNeedsInput},
		{"deleted parent", "deleted", "acknowledged", "tD", asking, taskStatusNeedsInput},
		{"question without a turn", "deleted", "acknowledged", "tD", turnless, taskStatusNeedsInput},
		{"pending decision card", "archived", "acknowledged", "tD", card, taskStatusDone},
		{"delivered to live parent", "live", "acknowledged", "w1t", asking, taskStatusDone},
		{"another goal's worker", "other", "acknowledged", "tD", asking, taskStatusDone},
		{"still in delivery", "live", "claimed", "tD", asking, taskStatusDone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := fmt.Sprintf(`{"sessionId":"repo-child","deliveryState":%q,"deliveredTurnId":%q}`, tc.state, tc.turn)
			d := doneTaskDaemon(t, turns, tc.activities, "", report)
			d.taskRoute = true
			d.set("POST /api/v1/orchestrators", 201, `{"orchestrator":{"id":"repo-orch","projectId":"repo"}}`)
			d.set("POST /api/v1/sessions/repo-orch/conversation/messages", 202, `{"turnId":"t1","state":"queued"}`)
			parent := "repo-w1"
			switch tc.parent {
			case "archived":
				d.set("GET /api/v1/sessions/repo-w1", 200, `{"session":{"id":"repo-w1","mode":"chat","isTerminated":true}}`)
			case "deleted":
				d.set("GET /api/v1/sessions/repo-w1", 404, `{"error":"not_found","code":"SESSION_NOT_FOUND","message":"gone"}`)
			case "other":
				parent = "repo-w2"
			}
			d.setFunc("GET /api/v1/sessions", func() (int, string) {
				queries := d.queries()
				q, _ := url.ParseQuery(queries[len(queries)-1])
				if q.Get("project") != "repo" || q.Get("parentSessionId") != parent || q.Get("kind") != "worker" {
					return 200, `{"sessions":[]}`
				}
				return 200, fmt.Sprintf(`{"sessions":[{"id":"repo-child","kind":"worker","projectId":"repo","parentSessionId":%q}]}`, parent)
			})
			for _, args := range [][]string{
				{"status", "repo-orch:t1"},
				{"wait", "repo-orch:t1", "--until", "done", "--timeout", "2s"},
				{"start", "fix calc", "-p", "repo", "--wait", "--timeout", "2s"},
			} {
				out, _, err := executeCLI(t, fakeClockDeps(), append(append([]string{"task"}, args...), "--json")...)
				got := taskJSON(t, out)
				if got.Status != tc.want || !slices.Equal(got.SessionIDs, []string{"repo-orch", "repo-w1"}) {
					t.Errorf("%s = %+v, want %s for the orchestrator and direct worker", args[0], got, tc.want)
				}
				if tc.want == taskStatusNeedsInput && (ExitCode(err) != taskExitNeedsInput || !strings.Contains(got.Fix, "session repo-orch")) {
					t.Errorf("%s exit %d, fix %q, want exit 3 naming the orchestrator", args[0], ExitCode(err), got.Fix)
				}
			}
		})
	}
}

func TestTaskWaitForAQuestionInTheSameSecondAsAReport(t *testing.T) {
	ctx := context.Background()
	w := newDeletedWorkers(t)
	parent := w.worker("work")
	child, err := w.store.CreateSession(ctx, domain.SessionRecord{
		ProjectID: "repo", ParentSessionID: parent, Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode,
		Mode: domain.SessionModeChat, ProvisionState: domain.SessionProvisionReady, CreatedAt: w.tick(), UpdatedAt: w.now,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: w.now},
	})
	w.must(err)
	w.settle("work", domain.TurnStateCompleted, "")
	w.settle("goal", domain.TurnStateCompleted, "")
	w.archive(parent)
	batch := w.report(child.ID)
	w.turn(w.boss, w.goalIn, "answer", batch.IdempotencyKey(), batch.Render())
	_, err = w.store.AcknowledgeReportBatch(ctx, "repo", "token", w.now.Add(100*time.Millisecond), "answer")
	w.must(err)

	check := func(turn, want string) {
		t.Helper()
		w.must(w.store.SettleTurnByID(ctx, turn, domain.TurnStateCompleted, "", w.now.Add(250*time.Millisecond)))
		w.must(w.store.UpsertActivity(ctx, w.goalIn.ID, "", domain.ConversationActivity{
			ID: turn, ProviderItemID: turn, RequestID: turn, Kind: domain.ActivityKindUserInput,
			Status: domain.ActivityStatusPending, Summary: "Proceed?", Detail: []byte(`{}`),
		}, w.now.Add(600*time.Millisecond)))
		out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", string(w.boss.ID)+":goal", "--json", "--timeout", "5s")
		if got := taskJSON(t, out); got.Status != want || !slices.Equal(got.SessionIDs, []string{string(w.boss.ID), string(parent)}) {
			t.Errorf("question from %s: %+v, %v, want %s and only the direct worker", turn, got, err, want)
		}
	}
	check("answer", taskStatusNeedsInput)
	w.must(w.store.ResolveApproval(ctx, w.goalIn.ID, "answer", `{"action":"accept"}`, w.tick()))
	w.turn(w.boss, w.goalIn, "other", "typed", "different request")
	check("other", taskStatusDone)
}

func TestTaskDoneRule(t *testing.T) {
	task := `{"id":"t1","state":"completed"}`
	reply := `{"id":"m1","turnId":"t1","sequence":3,"role":"assistant","text":"started a worker"}`
	answerReply := `{"id":"m2","turnId":"tD","sequence":9,"role":"assistant","text":"all done: tests pass"}`
	for _, tc := range []struct {
		name, turns, activities, messages, reports string
		want, wantReason, wantReply                string
	}{
		{
			name: "pending report", turns: task, activities: spawnedW1, messages: reply,
			reports: `{"sessionId":"repo-w1","deliveryState":"pending"}`,
			want:    taskStatusRunning, wantReason: "has not reached the orchestrator",
		},
		{
			name: "report delivered into a running turn", turns: task + `,{"id":"tD","state":"running"}`, activities: spawnedW1, messages: reply,
			reports: `{"sessionId":"repo-w1","deliveryState":"acknowledged","deliveredTurnId":"tD"}`,
			want:    taskStatusRunning, wantReason: "answering its workers' reports",
		},
		{
			name: "delivered turn done", turns: task + `,{"id":"tD","state":"completed"}`, activities: spawnedW1, messages: reply + "," + answerReply,
			reports: `{"sessionId":"repo-w1","deliveryState":"acknowledged","deliveredTurnId":"tD"}`,
			want:    taskStatusDone, wantReply: "all done: tests pass",
		},
		{
			name: "worker started by the delivered turn", turns: task + `,{"id":"tD","state":"completed"}`,
			activities: spawnedW1 + `,{"turnId":"tD","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-w2"}}`,
			messages:   reply + "," + answerReply,
			reports:    `{"sessionId":"repo-w1","deliveryState":"acknowledged","deliveredTurnId":"tD"},{"sessionId":"repo-w2","deliveryState":"claimed"}`,
			want:       taskStatusRunning, wantReason: "repo-w2",
		},
		{
			name: "delivered turn not visible yet", turns: task, activities: spawnedW1, messages: reply,
			reports: `{"sessionId":"repo-w1","deliveryState":"acknowledged","deliveredTurnId":"tD"}`,
			want:    taskStatusRunning, wantReason: "not visible yet",
		},
		{
			name: "abandoned report", turns: task, activities: spawnedW1, messages: reply,
			reports: `{"sessionId":"repo-w1","deliveryState":"abandoned"}`,
			want:    taskStatusDone, wantReply: "started a worker",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doneTaskDaemon(t, tc.turns, tc.activities, tc.messages, tc.reports)
			out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orch:t1", "--json")
			if got := taskJSON(t, out); got.Status != tc.want || !strings.Contains(got.Reason, tc.wantReason) {
				t.Fatalf("status = %+v, want %s (%q)", got, tc.want, tc.wantReason)
			}
			if tc.want != taskStatusDone {
				return
			}
			out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-orch:t1", "--until", "done", "--json")
			if got := taskJSON(t, out); err != nil || got.Status != taskStatusDone || got.Reply != tc.wantReply {
				t.Fatalf("wait = %+v, %v; want done with reply %q", got, err, tc.wantReply)
			}
		})
	}
}

func TestTaskFailedWorkerFailsWhileAReportIsPending(t *testing.T) {
	spawned := spawnedW1 + `,{"turnId":"t1","activityKind":"ao_action","status":"completed","detail":{"action":"session.spawned","targetSessionId":"repo-w2"}}`
	d := doneTaskDaemon(t, `{"id":"t1","state":"completed"}`, spawned, "", `{"sessionId":"repo-w1","deliveryState":"pending"}`)
	d.set("GET /api/v1/sessions/repo-w2/conversation", 200, `{"turns":[{"id":"w2t","state":"failed","errorMessage":"boom"}]}`)
	out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orch:t1", "--json")
	if got := taskJSON(t, out); got.Status != taskStatusFailed || !strings.Contains(got.Reason, "repo-w2") {
		t.Fatalf("status = %+v, want failed naming repo-w2", got)
	}
}

func TestTaskWaitUntilDoneFollowsReportDelivery(t *testing.T) {
	d := doneTaskDaemon(t, `{"id":"t1","state":"completed"}`, spawnedW1, "", `{"sessionId":"repo-w1","deliveryState":"pending"}`)
	polls := 0
	d.setFunc("GET /api/v1/reports", func() (int, string) {
		polls++
		if polls < 3 {
			return 200, `{"recordsDeliveredTurn":true,"reports":[{"sessionId":"repo-w1","deliveryState":"claimed"}]}`
		}
		d.set("GET /api/v1/sessions/repo-orch/conversation", 200, `{"turns":[{"id":"t1","state":"completed"},{"id":"tD","state":"completed"}],"activities":[`+spawnedW1+`],"messages":[{"id":"m2","turnId":"tD","sequence":9,"role":"assistant","text":"\u001b[1mmerged\u001b[0m"}]}`)
		return 200, `{"recordsDeliveredTurn":true,"reports":[{"sessionId":"repo-w1","deliveryState":"acknowledged","deliveredTurnId":"tD"}]}`
	})
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-orch:t1", "--until", "done")
	if err != nil || !strings.Contains(out, "task repo-orch:t1: done") || !strings.HasSuffix(out, "\nmerged\n") {
		t.Fatalf("wait = %q, %v", out, err)
	}
	if !strings.Contains(strings.Join(d.queries(), " "), "sessionId=repo-w1") {
		t.Fatalf("reports were not read for the worker: %v", d.queries())
	}
}

func TestTaskDoneWaitsForBackgroundTasks(t *testing.T) {
	d := doneTaskDaemon(t, `{"id":"t1","state":"completed"}`, spawnedW1, "", "")
	d.set("GET /api/v1/sessions/repo-w1/background-tasks", 200, `{"tasks":[{"description":"npm test","state":"running"}]}`)
	out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orch:t1", "--json")
	if got := taskJSON(t, out); got.Status != taskStatusRunning || !strings.Contains(got.Reason, "npm test") {
		t.Fatalf("status = %+v", got)
	}
	d.set("GET /api/v1/sessions/repo-w1/background-tasks", 403, `{"error":"forbidden","code":"GRANT_REFUSED","message":"no catalog entry"}`)
	out, _, _ = executeCLI(t, fakeClockDeps(), "task", "status", "repo-orch:t1", "--json")
	if got := taskJSON(t, out); got.Status != taskStatusDone {
		t.Fatalf("status when an older host refuses the background-task read = %+v", got)
	}
}

const backlogRouteKey = "GET /api/v1/backlog"

func queuedTask(status, turn, extra string) string {
	return `{"id":"task-` + status + `","status":"` + status + `","originTurnId":"` + turn + `"` + extra + `}`
}

func ranTask(status, turn, session string) string {
	return queuedTask(status, turn, `,"sessionId":"`+session+`"`)
}

func TestTaskWaitWaitsForQueuedWorkers(t *testing.T) {
	const done = `{"id":"t1","state":"completed"}`
	const retried = `{"id":"t1","state":"failed"},{"id":"t2","state":"completed","retryOfTurnId":"t1"}`
	expired := queuedTask("expired", "t1", `,"errorMessage":"Expired while waiting in the queue"`)
	failed := queuedTask("failed", "t1", `,"errorMessage":"agent is not installed"`)
	orch := []any{"repo-orch"}
	withW1 := []any{"repo-orch", "repo-w1"}
	for _, tc := range []struct {
		name, turns, activities, tasks, worker string
		want, wantReason                       string
		wantSessions                           []any
	}{
		{name: "still queued", turns: done, tasks: queuedTask("queued", "t1", ""), want: taskStatusRunning, wantReason: "1 queued worker", wantSessions: orch},
		{name: "starting", turns: done, tasks: queuedTask("starting", "t1", ""), want: taskStatusRunning, wantReason: "1 queued worker", wantSessions: orch},
		{name: "started and still working", turns: done, tasks: ranTask("running", "t1", "repo-w1"), worker: "running", want: taskStatusRunning, wantReason: "repo-w1 (running)", wantSessions: withW1},
		{name: "started and finished its turn", turns: done, tasks: ranTask("running", "t1", "repo-w1"), want: taskStatusDone, wantReason: "1 worker(s) finished", wantSessions: withW1},
		{name: "ended", turns: done, tasks: ranTask("finished", "t1", "repo-w1"), want: taskStatusDone, wantReason: "1 worker(s) finished", wantSessions: withW1},
		{name: "also recorded on the turn", turns: done, activities: spawnedW1, tasks: ranTask("running", "t1", "repo-w1"), want: taskStatusDone, wantReason: "1 worker(s) finished", wantSessions: withW1},
		{name: "expired", turns: done, tasks: expired, want: taskStatusFailed, wantReason: "Expired while waiting in the queue", wantSessions: orch},
		{name: "failed to launch", turns: done, tasks: failed, want: taskStatusFailed, wantReason: "agent is not installed", wantSessions: orch},
		{name: "removed", turns: done, tasks: queuedTask("removed", "t1", ""), want: taskStatusDone, wantSessions: orch},
		{name: "queued into another project", turns: done, tasks: queuedTask("queued", "t1", `,"projectId":"other"`), want: taskStatusRunning, wantReason: "1 queued worker", wantSessions: orch},
		{name: "another turn's task", turns: done, tasks: queuedTask("queued", "t9", ""), want: taskStatusDone, wantSessions: orch},
		{name: "a host that does not record the turn", turns: done, tasks: `{"id":"task-1","status":"queued"},{"id":"task-2","status":"running","sessionId":"repo-w2"}`, want: taskStatusDone, wantSessions: orch},
		{name: "an earlier attempt's failure", turns: retried, tasks: queuedTask("expired", "t1", ""), want: taskStatusDone, wantSessions: orch},
		{name: "an earlier attempt's task still queued", turns: retried, tasks: queuedTask("queued", "t1", ""), want: taskStatusRunning, wantReason: "1 queued worker", wantSessions: orch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := doneTaskDaemon(t, tc.turns, tc.activities, "", "")
			d.set(backlogRouteKey, 200, `{"tasks":[`+tc.tasks+`],"projects":[]}`)
			if tc.worker != "" {
				d.set("GET /api/v1/sessions/repo-w1/conversation", 200, `{"turns":[{"id":"w1t","state":"`+tc.worker+`"}]}`)
			}
			out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orch:t1", "--json")
			got := decodeTaskResult(t, out)
			if got["status"] != tc.want || !strings.Contains(got["reason"].(string), tc.wantReason) || !reflect.DeepEqual(got["sessionIds"], tc.wantSessions) {
				t.Fatalf("status = %v, want %s (%q) with %v", got, tc.want, tc.wantReason, tc.wantSessions)
			}
			if slices.ContainsFunc(d.queries(), func(q string) bool { return strings.Contains(q, "originTurnId=") && strings.Contains(q, "project=") }) {
				t.Fatalf("the queue read was narrowed to one project: %v", d.queries())
			}
		})
	}
}

func TestTaskWaitHoldsAGoalOpenUntilItsQueuedWorkersFinish(t *testing.T) {
	for _, args := range [][]string{{"--until", "done"}, nil} {
		d := doneTaskDaemon(t, `{"id":"t1","state":"completed"}`, "", "", "")
		reads := 0
		d.setFunc(backlogRouteKey, func() (int, string) {
			if reads++; args == nil || reads < 3 {
				return 200, `{"tasks":[` + queuedTask("queued", "t1", "") + `]}`
			}
			return 200, `{"tasks":[` + ranTask("finished", "t1", "repo-w1") + `]}`
		})
		out, _, err := executeCLI(t, fakeClockDeps(), append([]string{"task", "wait", "repo-orch:t1", "--json"}, args...)...)
		got := taskJSON(t, out)
		if err != nil {
			t.Fatalf("wait %v = %v", args, err)
		}
		if args != nil && (got.Status != taskStatusDone || reads < 3) {
			t.Fatalf("wait %v = %+v after %d reads, want done once the queued worker finished", args, got, reads)
		}
		if args == nil && got.Status != taskStatusRunning {
			t.Fatalf("wait = %+v, want running while a worker is queued", got)
		}
		if !slices.ContainsFunc(d.queries(), func(q string) bool { return strings.Contains(q, "originTurnId=t1") }) {
			t.Fatalf("the queue was not asked for the goal's turn: %v", d.queries())
		}
	}
}

func TestTaskDoneFollowsQueuedWorkersAcrossReports(t *testing.T) {
	const turns = `{"id":"t1","state":"completed"},{"id":"tD","state":"completed"}`
	delivered := `{"sessionId":"repo-w1","deliveryState":"acknowledged","deliveredTurnId":"tD"}`
	for _, tc := range []struct {
		name, tasks, reports, want, wantReason string
		route                                  bool
	}{
		{name: "queued by the turn that answered a report", tasks: queuedTask("queued", "tD", ""), reports: delivered, want: taskStatusRunning, wantReason: "1 queued worker"},
		{name: "queued worker's report pending", tasks: ranTask("running", "t1", "repo-w2"), reports: `{"sessionId":"repo-w2","deliveryState":"pending"}`, want: taskStatusRunning, wantReason: "repo-w2 has not reached"},
		{name: "through the task route", tasks: queuedTask("queued", "t1", ""), want: taskStatusRunning, wantReason: "1 queued worker", route: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := doneTaskDaemon(t, turns, spawnedW1, "", tc.reports)
			d.taskRoute = tc.route
			d.set(backlogRouteKey, 200, `{"tasks":[`+tc.tasks+`]}`)
			out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orch:t1", "--json")
			if got := taskJSON(t, out); got.Status != tc.want || !strings.Contains(got.Reason, tc.wantReason) {
				t.Fatalf("status = %+v, want %s (%q)", got, tc.want, tc.wantReason)
			}
		})
	}
}

func TestTaskStatusReadsEveryPageOfQueuedWorkers(t *testing.T) {
	d := doneTaskDaemon(t, `{"id":"t1","state":"completed"}`, "", "", "")
	pages := 0
	d.setFunc(backlogRouteKey, func() (int, string) {
		if pages++; pages == 1 {
			return 200, `{"tasks":[` + ranTask("finished", "t1", "repo-w1") + `],"nextOffset":500}`
		}
		return 200, `{"tasks":[` + queuedTask("queued", "t1", "") + `]}`
	})
	out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orch:t1", "--json")
	if got := taskJSON(t, out); got.Status != taskStatusRunning || !slices.Contains(d.queries(), "offset=500&originTurnId=t1") {
		t.Fatalf("status = %+v after %v", got, d.queries())
	}
}

func TestTaskStatusStopsPagingAHostThatIgnoresTheTurnFilter(t *testing.T) {
	d := doneTaskDaemon(t, `{"id":"t1","state":"completed"}`, "", "", "")
	d.set(backlogRouteKey, 200, `{"tasks":[{"id":"task-1","status":"queued"}],"nextOffset":500}`)
	out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orch:t1", "--json")
	if got := taskJSON(t, out); got.Status != taskStatusDone || d.count(backlogRouteKey) != 1 {
		t.Fatalf("status = %+v after %d pages, want done after one", got, d.count(backlogRouteKey))
	}
}

func TestTaskStatusAgainstHostsThatCannotListQueuedWorkers(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{name: "no such route", status: 404, body: `{"error":"not_found","code":"ROUTE_NOT_FOUND","message":"no handler"}`, want: taskStatusDone},
		{name: "not implemented", status: 501, body: `{"error":"not_implemented","code":"NOT_IMPLEMENTED","message":"no backlog"}`, want: taskStatusDone},
		{name: "not in an older host's catalog", status: 403, body: `{"error":"forbidden","code":"GRANT_REFUSED","message":"no entry","details":{"reason":"not_in_catalog"}}`, want: taskStatusDone},
		{name: "outside the grant's projects", status: 403, body: `{"error":"forbidden","code":"GRANT_REFUSED","message":"limited","details":{"reason":"project"}}`, want: taskStatusFailed},
		{name: "above the grant's level", status: 403, body: `{"error":"forbidden","code":"GRANT_REFUSED","message":"level","details":{"reason":"level"}}`, want: taskStatusFailed},
		{name: "a refusal that gives no reason", status: 403, body: `{"error":"forbidden","code":"GRANT_REFUSED","message":"no"}`, want: taskStatusFailed},
		{name: "an invalid agent token", status: 401, body: `{"error":"unauthorized","code":"AGENT_TOKEN_INVALID","message":"expired"}`, want: taskStatusFailed},
		{name: "a forbidden service key", status: 403, body: `{"error":"forbidden","code":"SERVICE_KEY_FORBIDDEN","message":"no"}`, want: taskStatusFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := doneTaskDaemon(t, `{"id":"t1","state":"completed"}`, spawnedW1, "", "")
			d.set(backlogRouteKey, tc.status, tc.body)
			out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orch:t1", "--json")
			if got := taskJSON(t, out); got.Status != tc.want {
				t.Fatalf("status = %+v, want %s", got, tc.want)
			}
		})
	}
}

func TestTaskWaitWithoutUntilDoneReadsNoReports(t *testing.T) {
	d := doneTaskDaemon(t, `{"id":"t1","state":"completed"}`, spawnedW1, "", `{"sessionId":"repo-w1","deliveryState":"pending"}`)
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-orch:t1", "--json")
	if got := taskJSON(t, out); err != nil || got.Status != taskStatusDone {
		t.Fatalf("wait = %+v, %v", got, err)
	}
	if d.saw("GET /api/v1/reports") {
		t.Fatal("plain wait read the reports")
	}
}

func TestTaskWaitUntilDoneRefusals(t *testing.T) {
	t.Run("old host", func(t *testing.T) {
		d := doneTaskDaemon(t, `{"id":"t1","state":"completed"}`, spawnedW1, "", "")
		d.set("GET /api/v1/reports", 200, `{"reports":[{"sessionId":"repo-w1"}]}`)
		_, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-orch:t1", "--until", "done")
		if ExitCode(err) != 1 || !strings.Contains(err.Error(), "update it") {
			t.Fatalf("err = %v", err)
		}
		out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orch:t1", "--json")
		if got := taskJSON(t, out); got.Status != taskStatusDone {
			t.Fatalf("status on an old host = %+v, want main's rule", got)
		}
	})
	t.Run("terminal task", func(t *testing.T) {
		_, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-orch:tui-1800000000000", "--until", "done")
		if ExitCode(err) != 2 || !strings.Contains(err.Error(), "chat session") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("terminal session", func(t *testing.T) {
		d := newTaskDaemon(t)
		d.set("GET /api/v1/sessions/repo-t", 200, `{"session":{"id":"repo-t","projectId":"repo","harness":"claude-code","mode":"tui","provisionState":"ready","activity":{"state":"active"}}}`)
		_, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-t", "--until", "done")
		if ExitCode(err) != 2 || !strings.Contains(err.Error(), "chat session") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("cloud", func(t *testing.T) {
		_, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-orch:t1", "--until", "done", "--host", "cloud")
		if ExitCode(err) != 2 || !strings.Contains(err.Error(), "Cloud") {
			t.Fatalf("err = %v", err)
		}
	})
}

func serveTaskRoute(w http.ResponseWriter, r *http.Request, root http.Handler, session string, ledger domain.StaffingReader, queue domain.QueuedWorkReader) {
	status, err := daemonTaskStatus(r, root, session, r.URL.Query().Get("turn"), ledger, queue, nil)
	var api apiResponseError
	switch {
	case errors.As(err, &api):
		envelope.WriteAPIError(w, r, api.StatusCode, "error", api.ErrorBody.Code, err.Error(), nil)
	case err != nil:
		envelope.WriteAPIError(w, r, http.StatusBadGateway, "bad_gateway", "TASK_STATUS_UNREADABLE", err.Error(), nil)
	default:
		envelope.WriteJSON(w, http.StatusOK, controllers.TaskStatusResponse(status))
	}
}

func (d *taskDaemon) count(key string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, r := range d.requests {
		if r == key {
			n++
		}
	}
	return n
}

const taskRouteKey = "GET /api/v1/sessions/repo-orch/task"

func TestTaskRouteRunsTheDoneRule(t *testing.T) {
	task := `{"id":"t1","state":"completed"}`
	reply := `{"id":"m1","turnId":"t1","sequence":3,"role":"assistant","text":"started a worker"}`
	answer := `{"id":"m2","turnId":"tD","sequence":9,"role":"assistant","text":"all done: tests pass"}`
	delivered := `{"sessionId":"repo-w1","deliveryState":"acknowledged","deliveredTurnId":"tD"}`

	d := doneTaskDaemon(t, task, spawnedW1, reply, `{"sessionId":"repo-w1","deliveryState":"pending"}`)
	d.taskRoute = true
	out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orch:t1", "--json")
	if got := taskJSON(t, out); got.Status != taskStatusRunning || !strings.Contains(got.Reason, "has not reached the orchestrator") {
		t.Fatalf("status with a pending report = %+v", got)
	}
	if d.count(taskRouteKey) != 1 || !strings.Contains(strings.Join(d.queries(), " "), "turn=t1") {
		t.Fatalf("route reads = %d, queries = %v", d.count(taskRouteKey), d.queries())
	}

	d = doneTaskDaemon(t, task+`,{"id":"tD","state":"completed"}`, spawnedW1, reply+","+answer, delivered)
	d.taskRoute = true
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-orch:t1", "--until", "done", "--json")
	if got := taskJSON(t, out); err != nil || got.Status != taskStatusDone || got.Reply != "all done: tests pass" || got.TaskID != "repo-orch:t1" {
		t.Fatalf("wait = %+v, %v", got, err)
	}
}

func TestTaskRouteDefaultsToTheLatestTaskTurn(t *testing.T) {
	d := doneTaskDaemon(t, `{"id":"t1","state":"completed"},{"id":"tD","state":"running"}`, spawnedW1,
		`{"id":"u1","turnId":"t1","sequence":1,"role":"user","text":"ship it"},{"id":"u2","turnId":"tD","sequence":5,"role":"user","text":"report","clientMessageId":"report-batch:ab12"}`,
		`{"sessionId":"repo-w1","deliveryState":"acknowledged","deliveredTurnId":"tD"}`)
	got, err := daemonTaskStatus(httptest.NewRequest(http.MethodGet, "/api/v1/sessions/repo-orch/task", nil), d.handler, "repo-orch", "", nil, nil, nil)
	if err != nil || got.TaskID != "repo-orch:t1" || got.Status != taskStatusRunning || !strings.Contains(got.Reason, "answering its workers' reports") {
		t.Fatalf("latest = %+v, %v", got, err)
	}
	var conv taskConversation
	if err := json.Unmarshal([]byte(`{"turns":[{"id":"t1","state":"running"},{"id":"tQ","state":"queued"},{"id":"tD","state":"queued"}],
		"messages":[{"turnId":"t1","role":"user"},{"turnId":"tQ","role":"user"},{"turnId":"tD","role":"user","clientMessageId":"report-batch:x"}]}`), &conv); err != nil {
		t.Fatal(err)
	}
	if got := conv.latestTaskTurn(""); got != "t1" {
		t.Fatalf("latest with a queued follow-up = %q, want the running t1", got)
	}
	conv.Turns[0].State = "completed"
	if got := conv.latestTaskTurn(""); got != "tQ" {
		t.Fatalf("latest after t1 = %q, want tQ", got)
	}

	d.setFunc("GET /api/v1/sessions/repo-orch/conversation", func() (int, string) {
		d.mu.Lock()
		query := d.lastQuery
		d.mu.Unlock()
		if query == "beforeSequence=50" {
			return 200, `{"oldestSequence":1,"turns":[{"id":"t1","state":"completed"}],"activities":[` + spawnedW1 + `],"messages":[{"id":"u1","turnId":"t1","sequence":1,"role":"user","text":"ship it"}]}`
		}
		return 200, `{"hasMoreBefore":true,"oldestSequence":50,"turns":[{"id":"tD","state":"completed"}],"messages":[{"id":"u2","turnId":"tD","sequence":50,"role":"user","text":"report","clientMessageId":"report-batch:ab12"}]}`
	})
	if got, err := daemonTaskStatus(httptest.NewRequest(http.MethodGet, "/api/v1/sessions/repo-orch/task", nil), d.handler, "repo-orch", "", nil, nil, nil); err != nil || got.TaskID != "repo-orch:t1" {
		t.Fatalf("latest behind a page of reports = %+v, %v", got, err)
	}
}

func TestTaskRouteRefusals(t *testing.T) {
	d := newTaskDaemon(t)
	d.set("GET /api/v1/sessions/repo-gone", 404, `{"error":"not_found","code":"SESSION_NOT_FOUND","message":"session not found"}`)
	d.set("GET /api/v1/sessions/repo-gone/conversation", 404, `{"error":"not_found","code":"SESSION_NOT_FOUND","message":"session not found"}`)
	d.set("GET /api/v1/sessions/repo-t", 200, `{"session":{"id":"repo-t","projectId":"repo","mode":"tui","provisionState":"ready","activity":{"state":"active"}}}`)
	d.set("GET /api/v1/sessions/repo-t/conversation", 409, `{"error":"conflict","code":"SESSION_MODE_MISMATCH","message":"terminal"}`)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/x/task", nil)
	for _, tc := range []struct {
		session, turn string
		status        int
		code          string
	}{
		{"repo-gone", "", http.StatusNotFound, "SESSION_NOT_FOUND"},
		{"repo-gone", "first", http.StatusNotFound, "SESSION_NOT_FOUND"},
		{"repo-t", "", http.StatusConflict, "SESSION_MODE_MISMATCH"},
		{"repo-t", "first", http.StatusConflict, "SESSION_MODE_MISMATCH"},
		{"repo-t", "tui-1800000000000", http.StatusConflict, "SESSION_MODE_MISMATCH"},
	} {
		_, err := daemonTaskStatus(req, d.handler, tc.session, tc.turn, nil, nil, nil)
		var api interface{ APIError() (int, string, string) }
		if !errors.As(err, &api) {
			t.Fatalf("%s %q: err = %v", tc.session, tc.turn, err)
		}
		if status, code, _ := api.APIError(); status != tc.status || code != tc.code {
			t.Errorf("%s %q: %d %s, want %d %s", tc.session, tc.turn, status, code, tc.status, tc.code)
		}
	}
}

func TestTaskRouteSubReadsKeepTheCaller(t *testing.T) {
	var seen []string
	root := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.RequestURI()+" "+r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"SESSION_NOT_FOUND","message":"gone"}`))
	})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/repo-1/task", nil)
	req.Header.Set("Authorization", "Bearer aot_scoped")
	_, _ = daemonTaskStatus(req, root, "repo-1", "first", nil, nil, nil)
	if len(seen) == 0 || seen[0] != "GET /api/v1/sessions/repo-1 Bearer aot_scoped" {
		t.Fatalf("sub-reads = %q", seen)
	}
}

func TestTaskStatusReadsOnlyTheRouteWhenItExists(t *testing.T) {
	d := newTaskDaemon(t)
	d.set(taskRouteKey, 200, `{"status":"done","taskId":"repo-orch:t1","sessionIds":["repo-orch","repo-w1"],"reason":"the orchestrator and its 1 worker(s) finished","fix":"","reply":"merged","url":"http://x/s"}`)
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-orch:t1", "--until", "done", "--json")
	got := taskJSON(t, out)
	if err != nil || got.Status != taskStatusDone || got.Reply != "merged" || got.URL != "http://x/s" || len(got.SessionIDs) != 2 {
		t.Fatalf("wait = %+v, %v", got, err)
	}
	for _, r := range d.requests {
		if r != taskRouteKey {
			t.Fatalf("read %s besides the route: %v", r, d.requests)
		}
	}
}

func TestTaskWaitOnAnOldHostTriesTheRouteOnce(t *testing.T) {
	d := doneTaskDaemon(t, `{"id":"t1","state":"completed"}`, spawnedW1, "", `{"sessionId":"repo-w1","deliveryState":"pending"}`)
	polls := 0
	d.setFunc("GET /api/v1/reports", func() (int, string) {
		if polls++; polls < 3 {
			return 200, `{"recordsDeliveredTurn":true,"reports":[{"sessionId":"repo-w1","deliveryState":"claimed"}]}`
		}
		return 200, `{"recordsDeliveredTurn":true,"reports":[{"sessionId":"repo-w1","deliveryState":"abandoned"}]}`
	})
	d.set(taskRouteKey, 404, `{"error":"not_found","code":"ROUTE_NOT_FOUND","message":"GET /api/v1/sessions/repo-orch/task has no handler"}`)
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-orch:t1", "--until", "done", "--json")
	if got := taskJSON(t, out); err != nil || got.Status != taskStatusDone {
		t.Fatalf("wait = %+v, %v", got, err)
	}
	if n := d.count(taskRouteKey); n != 1 || polls < 3 {
		t.Fatalf("route tried %d times over %d polls, want once", n, polls)
	}
}

func TestTaskRouteKeepsAWorkerGrantRefusal(t *testing.T) {
	codes := map[bool]int{}
	for _, route := range []bool{false, true} {
		d := doneTaskDaemon(t, `{"id":"t1","state":"completed"}`, spawnedW1, "", "")
		d.taskRoute = route
		d.set("GET /api/v1/sessions/repo-w1", 403, `{"error":"forbidden","code":"GRANT_REFUSED","message":"outside this grant"}`)
		_, _, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orch:t1", "--json")
		codes[route] = ExitCode(err)
	}
	if codes[true] != codes[false] || codes[false] == 0 {
		t.Fatalf("exit codes with and without the route = %v", codes)
	}
}

var teamOrchestrator = strings.Replace(doneOrchestrator, `"mode":"chat"`, `"kind":"orchestrator","mode":"chat"`, 1)

func teamTurn(id, state string) string { return `{"id":"` + id + `","state":"` + state + `"}` }

func teamAnswer(turn, entry, extra string) string {
	return `{"id":"m-` + turn + `","turnId":"` + turn + `","role":"user","clientMessageId":"decision:` + entry + `","text":` +
		jsonQuote("Decision on your call \"Start a team for this request?\"\nao://decisions/dec_1\n"+extra) + `}`
}

func teamCall(id, origin, state, choice string, option int, standing, delivery string) string {
	return fmt.Sprintf(`{"id":%q,"originTurnId":%q,"ownerSessionId":"repo-orch","state":%q,"choice":%q,"option":%d,"standingEntryId":%q,"delivery":%q,"deliveredAnswerEntryIds":[%q]}`,
		id, origin, state, choice, option, standing, delivery, standing)
}

func teamDaemon(t *testing.T, turns, messages, activities, calls string) *taskDaemon {
	t.Helper()
	d := doneTaskDaemon(t, turns, activities, messages, "")
	d.set("GET /api/v1/sessions/repo-orch", 200, teamOrchestrator)
	d.set("GET /api/v1/decisions", 200, `{"calls":[`+calls+`]}`)
	return d
}

func TestTaskStatusTeamRequest(t *testing.T) {
	asked, done2, run2 := teamTurn("t1", "completed"), teamTurn("t2", "completed"), teamTurn("t2", "running")
	yes := teamCall("dec_1", "t1", "in_progress", "option", 1, "dent-1", "sent")
	no := teamCall("dec_1", "t1", "in_progress", "option", 2, "dent-1", "sent")
	open := teamCall("dec_1", "t1", "needs_you", "", 0, "", "")
	spawnedInAnswer := strings.ReplaceAll(spawnedW1, `"t1"`, `"t2"`)
	for _, tc := range []struct {
		name, turns, messages, activities, calls string
		want, wantReason                         string
		wantWorkers                              int
	}{
		{name: "waiting for the answer", turns: asked, calls: open, want: taskStatusNeedsInput, wantReason: "team request"},
		{name: "waiting while the turn still runs", turns: teamTurn("t1", "running"), calls: open, want: taskStatusNeedsInput, wantReason: "team request"},
		{name: "a stopped goal stays failed", turns: teamTurn("t1", "interrupted"), calls: open, want: taskStatusFailed, wantReason: "interrupted"},
		{name: "a withdrawn call ends the wait", turns: asked, calls: teamCall("dec_1", "t1", "withdrawn", "", 0, "", ""), want: taskStatusDone},
		{name: "an older service ignores the filter", turns: asked, calls: `{"id":"dec_9","state":"needs_you"}`, want: taskStatusDone},
		{
			name: "approved and not delivered is queued", turns: asked,
			calls: teamCall("dec_1", "t1", "in_progress", "option", 1, "dent-1", "pending"),
			want:  taskStatusQueued, wantReason: "waiting to reach the orchestrator",
		},
		{name: "approved answer turn running", turns: asked + "," + run2, messages: teamAnswer("t2", "dent-1", ""), calls: yes, want: taskStatusRunning},
		{
			name: "approved counts the workers the answer turn started", turns: asked + "," + done2, messages: teamAnswer("t2", "dent-1", ""),
			activities: spawnedInAnswer, calls: yes, want: taskStatusDone, wantWorkers: 1,
		},
		{
			name: "a retried answer turn", turns: asked + `,{"id":"t2","state":"failed"},{"id":"t3","state":"running","retryOfTurnId":"t2"}`,
			messages: teamAnswer("t2", "dent-1", ""), calls: yes, want: taskStatusRunning,
		},
		{
			name: "a stale answer turn does not join", turns: asked + "," + run2,
			messages: teamAnswer("t2", "dent-1", domain.StaleDecisionAnswerPrefix+"the goal was stopped."), calls: yes, want: taskStatusDone,
		},
		{name: "declined", turns: asked, calls: no, want: taskStatusFailed, wantReason: "declined"},
		{name: "declined and delivered", turns: asked + "," + done2, messages: teamAnswer("t2", "dent-1", ""), calls: no, want: taskStatusFailed, wantReason: "declined"},
		{name: "dismissed", turns: asked, calls: teamCall("dec_1", "t1", "dismissed", "", 0, "dent-1", "sent"), want: taskStatusFailed, wantReason: "declined"},
		{name: "something else continues", turns: asked + "," + done2, messages: teamAnswer("t2", "dent-1", ""), calls: teamCall("dec_1", "t1", "in_progress", "other", 0, "dent-1", "sent"), want: taskStatusDone},
		{
			name: "no changed to start, not yet delivered", turns: asked + "," + done2, messages: teamAnswer("t2", "dent-1", ""),
			calls: teamCall("dec_1", "t1", "in_progress", "option", 1, "dent-2", "pending"), want: taskStatusQueued,
		},
		{
			name: "no changed to start, delivered", turns: asked + "," + done2 + "," + teamTurn("t3", "running"),
			messages: teamAnswer("t2", "dent-1", "") + "," + teamAnswer("t3", "dent-2", ""),
			calls:    teamCall("dec_1", "t1", "in_progress", "option", 1, "dent-2", "sent"), want: taskStatusRunning,
		},
		{
			name: "a further call from the answer turn", turns: asked + "," + done2, messages: teamAnswer("t2", "dent-1", ""),
			calls: yes + "," + teamCall("dec_2", "t2", "needs_you", "", 0, "", ""), want: taskStatusNeedsInput,
		},
		{
			name: "one declined and one approved", turns: asked + "," + done2, messages: teamAnswer("t2", "dent-1", ""),
			activities: spawnedInAnswer, calls: yes + "," + teamCall("dec_2", "t2", "in_progress", "option", 2, "dent-2", "sent"),
			want: taskStatusDone, wantWorkers: 1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			teamDaemon(t, tc.turns, tc.messages, tc.activities, tc.calls)
			out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orch:t1", "--json")
			got := taskJSON(t, out)
			if got.Status != tc.want || !strings.Contains(got.Reason, tc.wantReason) || len(got.SessionIDs) != 1+tc.wantWorkers {
				t.Fatalf("status = %+v, want %s (%q) with %d workers", got, tc.want, tc.wantReason, tc.wantWorkers)
			}
		})
	}
}

func TestTaskStatusTeamRequestOfAnEndedOrchestrator(t *testing.T) {
	ended := strings.Replace(teamOrchestrator, `"mode":"chat"`, `"mode":"chat","isTerminated":true`, 1)
	exited := strings.Replace(teamOrchestrator, `"state":"idle"`, `"state":"exited"`, 1)
	asked := teamTurn("t1", "completed")
	open := teamCall("dec_1", "t1", "needs_you", "", 0, "", "")
	pending := teamCall("dec_1", "t1", "in_progress", "option", 1, "dent-1", "pending")
	unsent := teamCall("dec_1", "t1", "in_progress", "option", 1, "dent-1", "no_session")
	sent := teamCall("dec_1", "t1", "in_progress", "option", 1, "dent-1", "sent")
	for _, tc := range []struct {
		name, session, turns, messages, activities, calls string
		want, wantReason, wantFix                         string
	}{
		{name: "call open", session: ended, turns: asked, calls: open, want: taskStatusFailed, wantReason: "archived before the task finished", wantFix: "new --request-id"},
		{name: "approved, not delivered", session: ended, turns: asked, calls: pending, want: taskStatusFailed, wantReason: "archived"},
		{name: "approved, nobody to deliver to", session: ended, turns: asked, calls: unsent, want: taskStatusFailed, wantReason: "archived"},
		{name: "a queued answer turn passes on", session: ended, turns: asked + "," + teamTurn("t2", "queued"), messages: teamAnswer("t2", "dent-1", ""), calls: sent, want: taskStatusQueued},
		{name: "workers already started", session: ended, turns: asked, activities: spawnedW1, calls: open, want: taskStatusDone},
		{name: "exited, call open", session: exited, turns: asked, calls: open, want: taskStatusNeedsInput},
		{name: "exited, approved", session: exited, turns: asked, calls: pending, want: taskStatusQueued},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := teamDaemon(t, tc.turns, tc.messages, tc.activities, tc.calls)
			d.set("GET /api/v1/sessions/repo-orch", 200, tc.session)
			out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orch:t1", "--json")
			got := taskJSON(t, out)
			if got.Status != tc.want || !strings.Contains(got.Reason, tc.wantReason) || !strings.Contains(got.Fix, tc.wantFix) {
				t.Fatalf("status = %+v, want %s (%q, fix %q)", got, tc.want, tc.wantReason, tc.wantFix)
			}
		})
	}
}

func TestTaskStatusTeamRequestAfterTheOrchestratorWasReplaced(t *testing.T) {
	asked := teamTurn("t1", "completed")
	for _, tc := range []struct {
		name, turns, messages, calls, want, wantReason string
	}{
		{
			name: "call open", turns: asked, calls: teamCall("dec_1", "t1", "needs_you", "", 0, "", ""),
			want: taskStatusFailed, wantReason: "restarted or replaced after repo-old",
		},
		{
			name: "the new one runs the queued answer", turns: asked + "," + teamTurn("t2", "running"), messages: teamAnswer("t2", "dent-1", ""),
			calls: teamCall("dec_1", "t1", "in_progress", "option", 1, "dent-1", "sent"), want: taskStatusRunning,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := teamDaemon(t, tc.turns, tc.messages, "", strings.ReplaceAll(tc.calls, `"ownerSessionId":"repo-orch"`, `"ownerSessionId":"repo-old"`))
			d.set("GET /api/v1/sessions/repo-old", 200, `{"session":{"id":"repo-old","projectId":"repo","kind":"orchestrator","mode":"chat","isTerminated":true,"provisionState":"ready","activity":{"state":"exited"}}}`)
			d.set("GET /api/v1/sessions/repo-old/conversation", 200, `{"turns":[]}`)
			d.set("GET /api/v1/sessions", 200, `{"sessions":[{"id":"repo-orch","projectId":"repo","mode":"chat","createdAt":"2027-01-01T00:00:00Z"}]}`)
			out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-old:t1", "--json")
			got := taskJSON(t, out)
			if got.Status != tc.want || !strings.Contains(got.Reason, tc.wantReason) {
				t.Fatalf("status = %+v, want %s (%q)", got, tc.want, tc.wantReason)
			}
		})
	}
}

func TestTaskWaitTeamRequest(t *testing.T) {
	d := teamDaemon(t, teamTurn("t1", "completed"), "", "", teamCall("dec_1", "t1", "needs_you", "", 0, "", ""))
	out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-orch:t1", "--json")
	if got := taskJSON(t, out); ExitCode(err) != taskExitNeedsInput || got.Status != taskStatusNeedsInput {
		t.Fatalf("wait on an open call = %+v, %v", got, err)
	}
	d.set("GET /api/v1/decisions", 200, `{"calls":[`+teamCall("dec_1", "t1", "in_progress", "option", 1, "dent-1", "pending")+`]}`)
	out, _, err = executeCLI(t, fakeClockDeps(), "task", "wait", "repo-orch:t1", "--timeout", "10s", "--json")
	if got := taskJSON(t, out); ExitCode(err) != taskExitStillQueued || got.Status != taskStatusQueued || !strings.Contains(got.Reason, "waiting to reach the orchestrator") {
		t.Fatalf("wait on an undelivered yes = %+v, %v", got, err)
	}
}

func TestTaskStatusTeamRequestFromAReportTurn(t *testing.T) {
	asked, reported := teamTurn("t1", "completed"), teamTurn("tD", "completed")
	open := teamCall("dec_1", "tD", "needs_you", "", 0, "", "")
	for _, tc := range []struct {
		name, turns, messages, calls, want, wantReason string
	}{
		{name: "call open", turns: asked + "," + reported, calls: open, want: taskStatusNeedsInput, wantReason: "team request"},
		{name: "call open, report turn running", turns: asked + "," + teamTurn("tD", "running"), calls: open, want: taskStatusNeedsInput, wantReason: "team request"},
		{
			name: "approved, not delivered", turns: asked + "," + reported,
			calls: teamCall("dec_1", "tD", "in_progress", "option", 1, "dent-1", "pending"),
			want:  taskStatusQueued, wantReason: "waiting to reach the orchestrator",
		},
		{
			name: "answer turn running", turns: asked + "," + reported + "," + teamTurn("t3", "running"), messages: teamAnswer("t3", "dent-1", ""),
			calls: teamCall("dec_1", "tD", "in_progress", "option", 1, "dent-1", "sent"), want: taskStatusRunning,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := teamDaemon(t, tc.turns, tc.messages, spawnedW1, tc.calls)
			d.set("GET /api/v1/reports", 200, `{"recordsDeliveredTurn":true,"reports":[{"sessionId":"repo-w1","deliveryState":"acknowledged","deliveredTurnId":"tD"}]}`)
			out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orch:t1", "--json")
			if got := taskJSON(t, out); got.Status != tc.want || !strings.Contains(got.Reason, tc.wantReason) {
				t.Fatalf("status = %+v, want %s (%q)", got, tc.want, tc.wantReason)
			}
			if tc.want != taskStatusNeedsInput {
				return
			}
			out, _, err := executeCLI(t, fakeClockDeps(), "task", "wait", "repo-orch:t1", "--until", "done", "--json")
			if got := taskJSON(t, out); ExitCode(err) != taskExitNeedsInput || got.Status != taskStatusNeedsInput {
				t.Fatalf("wait until done = %+v, %v, want needs_input", got, err)
			}
		})
	}
}

func TestTaskStatusOpenTeamRequestBehindAQueuedAnswer(t *testing.T) {
	asked, queued := teamTurn("t1", "completed"), teamTurn("t2", "queued")
	answered := teamCall("dec_1", "t1", "in_progress", "option", 1, "dent-1", "sent")
	for name, tc := range map[string]struct {
		turns, openFrom, activities, reports string
		wait                                 []string
	}{
		"raised by the goal turn": {turns: asked + "," + queued, openFrom: "t1", wait: []string{"wait", "repo-orch:t1"}},
		"raised by a report turn": {
			turns: asked + "," + teamTurn("tD", "completed") + "," + queued, openFrom: "tD", activities: spawnedW1,
			reports: `{"sessionId":"repo-w1","deliveryState":"acknowledged","deliveredTurnId":"tD"}`,
			// Only this mode follows report turns.
			wait: []string{"wait", "repo-orch:t1", "--until", "done"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			open := teamCall("dec_2", tc.openFrom, "needs_you", "", 0, "", "")
			d := teamDaemon(t, tc.turns, teamAnswer("t2", "dent-1", ""), tc.activities, answered+","+open)
			d.set("GET /api/v1/reports", 200, `{"recordsDeliveredTurn":true,"reports":[`+tc.reports+`]}`)
			for _, args := range [][]string{{"status", "repo-orch:t1"}, tc.wait} {
				out, _, _ := executeCLI(t, fakeClockDeps(), append(append([]string{"task"}, args...), "--json")...)
				if got := taskJSON(t, out); got.Status != taskStatusNeedsInput || !strings.Contains(got.Reason, "team request") {
					t.Fatalf("task %s = %+v, want needs_input for the open request", args[0], got)
				}
			}
		})
	}
}

func TestTaskStatusLatestSkipsATeamAnswer(t *testing.T) {
	turns := teamTurn("t1", "completed") + "," + teamTurn("t2", "completed")
	calls := teamCall("dec_1", "t1", "in_progress", "option", 1, "dent-1", "sent")
	for name, messages := range map[string]string{
		"answered":     teamAnswer("t2", "dent-1", ""),
		"stale answer": teamAnswer("t2", "dent-1", domain.StaleDecisionAnswerPrefix+"the goal was stopped."),
	} {
		t.Run(name, func(t *testing.T) {
			d := teamDaemon(t, turns, messages, "", calls)
			got, err := daemonTaskStatus(httptest.NewRequest(http.MethodGet, "/api/v1/sessions/repo-orch/task", nil), d.handler, "repo-orch", "latest", nil, nil, nil)
			if err != nil || got.TaskID != "repo-orch:t1" {
				t.Fatalf("latest = %+v, %v, want repo-orch:t1", got, err)
			}
		})
	}
}

// The answer to an older goal's team request comes after a newer goal ran. Read
// by the session alone, the work it started belongs to the goal that asked.
func TestTaskStatusLatestFollowsATeamAnswerToItsGoal(t *testing.T) {
	const asking = `{"id":"a1","turnId":"t2","activityKind":"approval","status":"pending"}`
	yes := teamCall("dec_1", "t1", "in_progress", "option", 1, "dent-1", "sent")
	no := teamCall("dec_1", "t1", "in_progress", "option", 2, "dent-1", "sent")
	dismissed := teamCall("dec_1", "t1", "dismissed", "", 0, "dent-1", "sent")
	// The orchestrator was busy, so the answer is in the ledger and no turn has it yet.
	held := teamCall("dec_1", "t1", "in_progress", "option", 1, "dent-1", "pending")
	changed := strings.Replace(held, `"standingEntryId":"dent-1"`, `"standingEntryId":"dent-2"`, 1)
	retried := teamTurn("t1", "interrupted") + `,{"id":"t1b","state":"completed","retryOfTurnId":"t1"},` + teamTurn("t3", "completed")
	for name, tc := range map[string]struct {
		turns, asker, answered, newer, messages, activities, calls string
		followed                                                   bool
		goal, want                                                 string
	}{
		"not sent yet":                                        {calls: held, goal: "t1", want: taskStatusQueued},
		"not sent yet, the newer goal runs":                   {newer: "running", calls: held, goal: "t3", want: taskStatusRunning},
		"not sent yet, the newer goal waits":                  {newer: "queued", calls: held, goal: "t3", want: taskStatusQueued},
		"not sent yet, the asker was stopped":                 {asker: "interrupted", calls: held, goal: "t3", want: taskStatusDone},
		"not sent yet, declined":                              {calls: strings.Replace(held, `"option":1`, `"option":2`, 1), goal: "t3", want: taskStatusDone},
		"not sent yet, the asker was stopped and retried":     {turns: retried, calls: held, goal: "t1", want: taskStatusQueued},
		"changed to yes, not sent yet":                        {answered: "completed", followed: true, calls: changed, goal: "t1", want: taskStatusQueued},
		"changed to yes, the first answer's turn was stopped": {answered: "interrupted", followed: true, calls: changed, goal: "t3", want: taskStatusDone},
		"not sent yet, by a replaced session":                 {calls: strings.Replace(held, "repo-orch", "repo-old", 1), goal: "t3", want: taskStatusDone},
		"cannot be sent":                                      {calls: strings.Replace(held, `"delivery":"pending"`, `"delivery":"no_session"`, 1), goal: "t3", want: taskStatusDone},
		"closed before it was sent":                           {calls: strings.Replace(held, "in_progress", "done", 1), goal: "t3", want: taskStatusDone},
		"sent, but not in this chat":                          {calls: yes, goal: "t3", want: taskStatusDone},
		"not answered yet":                                    {calls: teamCall("dec_1", "t1", "needs_you", "", 0, "", ""), goal: "t3", want: taskStatusDone},
		"running":                                             {answered: "running", goal: "t1", want: taskStatusRunning},
		"waits its turn":                                      {answered: "queued", goal: "t1", want: taskStatusQueued},
		"failed":                                              {answered: "failed", goal: "t1", want: taskStatusFailed},
		"stopped":                                             {answered: "interrupted", goal: "t1", want: taskStatusFailed},
		"declined":                                            {answered: "running", calls: no, goal: "t1", want: taskStatusRunning},
		"dismissed":                                           {answered: "running", calls: dismissed, goal: "t1", want: taskStatusRunning},
		"asks while the newer waits":                          {answered: "running", newer: "queued", activities: asking, goal: "t1", want: taskStatusNeedsInput},
		"acted on":                                            {answered: "completed", goal: "t3", want: taskStatusDone},
		"failed before the newer goal":                        {answered: "failed", followed: true, goal: "t3", want: taskStatusDone},
		"the newer goal runs":                                 {answered: "queued", newer: "running", goal: "t3", want: taskStatusRunning},
		"the newer goal waits":                                {answered: "running", newer: "queued", goal: "t3", want: taskStatusQueued},
		"stale, so it starts nothing":                         {answered: "running", messages: teamAnswer("t2", "dent-1", domain.StaleDecisionAnswerPrefix+"the goal was stopped."), goal: "t3", want: taskStatusDone},
		"not an answer the ledger sent":                       {answered: "running", messages: teamAnswer("t2", "dent-9", ""), goal: "t3", want: taskStatusDone},
	} {
		t.Run(name, func(t *testing.T) {
			asker, newer := teamTurn("t1", cmp.Or(tc.asker, "completed")), teamTurn("t3", cmp.Or(tc.newer, "completed"))
			turns, messages := asker+","+newer, ""
			if tc.answered != "" {
				answer := teamTurn("t2", tc.answered)
				turns, messages = turns+","+answer, cmp.Or(tc.messages, teamAnswer("t2", "dent-1", ""))
				if tc.followed {
					turns = asker + "," + answer + "," + newer
				}
			}
			d := teamDaemon(t, cmp.Or(tc.turns, turns), messages, tc.activities, cmp.Or(tc.calls, yes))
			read := func(turn string) domain.TaskStatus {
				t.Helper()
				got, err := daemonTaskStatus(httptest.NewRequest(http.MethodGet, "/api/v1/sessions/repo-orch/task", nil), d.handler, "repo-orch", turn, nil, nil, nil)
				if err != nil {
					t.Fatal(err)
				}
				return got
			}
			latest := read("latest")
			if latest.TaskID != "repo-orch:"+tc.goal || latest.Status != tc.want {
				t.Errorf("latest = %s %s (%s), want %s of %s", latest.TaskID, latest.Status, latest.Reason, tc.want, tc.goal)
			}
			if own := read(tc.goal); !reflect.DeepEqual(latest, own) {
				t.Errorf("latest = %+v, want what the goal's own id reads: %+v", latest, own)
			}
			// Without the status route the CLI picks the goal itself.
			local := &commandContext{deps: fakeClockDeps(), local: &localDaemon{caller: httptest.NewRequest(http.MethodGet, "/", nil), root: d.handler}}
			if got := local.observeTask(context.Background(), taskID{session: "repo-orch", latest: true}).result; got.Status != tc.want {
				t.Errorf("latest read in the CLI = %s (%s), want %s", got.Status, got.Reason, tc.want)
			}
		})
	}
}

func TestTaskTeamRequestForATokenCaller(t *testing.T) {
	d := teamDaemon(t, teamTurn("t1", "completed"), "", "", "")
	d.set("GET /api/v1/decisions", 403, `{"error":"forbidden","code":"GRANT_REFUSED","message":"not yours"}`)
	d.taskRoute = true
	d.ledger = func(context.Context, []string, []string) ([]domain.StaffingCall, error) {
		return []domain.StaffingCall{{Call: domain.DecisionCall{
			ID: "dec_1", State: domain.DecisionStateNeedsYou,
			Raised: domain.DecisionRaisedPayload{OriginTurnID: "t1", OwnerSessionID: "repo-orch"},
		}}}, nil
	}
	for _, args := range [][]string{{"status", "repo-orch:t1"}, {"wait", "repo-orch:t1"}} {
		out, _, _ := executeCLI(t, fakeClockDeps(), append(append([]string{"task"}, args...), "--json")...)
		if got := taskJSON(t, out); got.Status != taskStatusNeedsInput {
			t.Fatalf("task %s = %+v, want needs_input", args[0], got)
		}
	}
}
