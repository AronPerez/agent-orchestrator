package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	backlogsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/backlog"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func taskServer(t *testing.T, handler func(http.ResponseWriter, *http.Request)) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/internal/telemetry/") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestTaskAddPrintsPositionAndSlots(t *testing.T) {
	cfg := setConfigEnv(t)
	var body enqueueBacklogTaskDTO
	server := taskServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/projects/demo/backlog" {
			t.Fatalf("request=%s %s", r.Method, r.URL.Path)
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, `{"task":{"id":"task-ab12","projectId":"demo","name":"Fix","prompt":"repair it","priority":"high","status":"queued","createdBy":"human","createdAt":"2026-12-05T12:00:00Z","updatedAt":"2026-12-05T12:00:00Z"},"position":3,"slots":{"used":2,"limit":3}}`)
	})
	writeRunFileFor(t, cfg, server)
	out, errOut, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, "task", "add", "--project", "demo", "--prompt", "repair it", "--name", "Fix", "--priority", "high", "--expires", "7d")
	if err != nil {
		t.Fatalf("task add: %v\nstderr=%s", err, errOut)
	}
	if out != "Queued task-ab12 at position 3 in demo (2 of 3 backlog slots in use)\n" {
		t.Fatalf("output=%q", out)
	}
	if body.Priority != "high" || body.ExpiresInSeconds != 7*24*60*60 || body.Prompt != "repair it" {
		t.Fatalf("body=%+v", body)
	}
}

func TestTaskAddRequiresProjectAndPrompt(t *testing.T) {
	for _, args := range [][]string{
		{"task", "add", "--prompt", "work"},
		{"task", "add", "--project", "demo"},
	} {
		_, _, err := executeCLI(t, Deps{}, args...)
		if err == nil || ExitCode(err) != 2 {
			t.Fatalf("%v: error=%v code=%d", args, err, ExitCode(err))
		}
	}
}

func TestTaskAddPrintsCommittedIDWithoutSlots(t *testing.T) {
	cfg := setConfigEnv(t)
	server := taskServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"task":{"id":"task-ab12","projectId":"demo","status":"queued"},"position":0}`)
	})
	writeRunFileFor(t, cfg, server)
	out, errOut, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }},
		"task", "add", "--project", "demo", "--prompt", "work")
	if err != nil || out != "Queued task-ab12 in demo\n" {
		t.Fatalf("stdout=%q stderr=%q err=%v", out, errOut, err)
	}
}

func TestTaskListShowsContinuation(t *testing.T) {
	cfg := setConfigEnv(t)
	server := taskServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/backlog" || r.URL.Query().Get("offset") != "500" || r.URL.Query().Get("all") != "true" {
			t.Errorf("request=%s", r.URL)
		}
		_, _ = io.WriteString(w, `{"tasks":[{"id":"task-501","projectId":"demo","position":501}],"projects":[],"nextOffset":1000}`)
	})
	writeRunFileFor(t, cfg, server)
	out, errOut, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }},
		"task", "ls", "--all", "--offset", "500")
	if err != nil || !strings.Contains(out, "task-501") || !strings.Contains(out, "--offset 1000") {
		t.Fatalf("stdout=%q stderr=%q err=%v", out, errOut, err)
	}
}

func TestTaskListPrintsTableAndMachineScope(t *testing.T) {
	cfg := setConfigEnv(t)
	server := taskServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/backlog" || r.URL.Query().Get("project") != "demo" {
			t.Fatalf("request=%s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		_, _ = io.WriteString(w, `{"tasks":[{"id":"task-ab12","projectId":"demo","name":"Fix flaky test","prompt":"repair it","priority":"high","status":"queued","position":1,"createdBy":"human","createdAt":"2026-12-05T10:00:00Z","updatedAt":"2026-12-05T10:00:00Z"}],"projects":[{"projectId":"demo","slots":{"used":2,"limit":3}}]}`)
	})
	writeRunFileFor(t, cfg, server)
	out, errOut, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }, Now: func() time.Time { return time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC) }}, "task", "ls", "--project", "demo")
	if err != nil {
		t.Fatalf("task ls: %v\nstderr=%s", err, errOut)
	}
	for _, want := range []string{"ID", "task-ab12", "high", "Fix flaky test", "2h", "demo: 2 of 3 backlog slots in use · this queue is per machine"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
}

func TestTaskListSaysWhyAProjectIsHeld(t *testing.T) {
	cfg := setConfigEnv(t)
	server := taskServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"tasks":[],"projects":[{"projectId":"demo","slots":{"used":0,"limit":3},"hold":{"reason":"account_limit","message":"The default account has used its limit.","harness":"claude-code","resetsAt":"2026-12-11T12:00:00Z"}}]}`)
	})
	writeRunFileFor(t, cfg, server)
	out, errOut, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, "task", "ls")
	if err != nil {
		t.Fatalf("task ls: %v\nstderr=%s", err, errOut)
	}
	reset := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC).Local().Format("Mon Jan 2 15:04 MST")
	want := "demo: starts held. The default account has used its limit. Resets " + reset + "."
	if !strings.Contains(out, want) {
		t.Fatalf("output missing %q:\n%s", want, out)
	}
}

func TestTaskJSONOnAllCommands(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "add", args: []string{"task", "add", "--project", "demo", "--prompt", "work", "--json"}},
		{name: "list", args: []string{"task", "ls", "--json"}},
		{name: "remove", args: []string{"task", "rm", "task-1", "--json"}},
		{name: "bump", args: []string{"task", "bump", "task-1", "--json"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := setConfigEnv(t)
			server := taskServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodDelete {
					w.WriteHeader(http.StatusNoContent)
					return
				}
				if r.URL.Path == "/api/v1/backlog" {
					_, _ = io.WriteString(w, `{"tasks":[],"projects":[]}`)
					return
				}
				_, _ = io.WriteString(w, `{"task":{"id":"task-1","projectId":"demo","name":"","prompt":"work","priority":"normal","status":"queued","createdBy":"human","createdAt":"2026-12-05T12:00:00Z","updatedAt":"2026-12-05T12:00:00Z"},"position":1,"slots":{"used":0,"limit":3}}`)
			})
			writeRunFileFor(t, cfg, server)
			out, errOut, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, tt.args...)
			if err != nil {
				t.Fatalf("%v: %v\nstderr=%s", tt.args, err, errOut)
			}
			var decoded any
			if err := json.Unmarshal([]byte(out), &decoded); err != nil {
				t.Fatalf("output is not JSON: %q: %v", out, err)
			}
		})
	}
}

func TestTaskRemoveRunningExitsOne(t *testing.T) {
	cfg := setConfigEnv(t)
	server := taskServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, `{"error":"conflict","code":"BACKLOG_TASK_NOT_QUEUED","message":"Backlog task task-1 is running. End session demo-1 instead.","requestId":"request-1"}`)
	})
	writeRunFileFor(t, cfg, server)
	_, _, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, "task", "rm", "task-1")
	if err == nil || ExitCode(err) != 1 || !strings.Contains(err.Error(), "End session demo-1 instead") {
		t.Fatalf("error=%v code=%d", err, ExitCode(err))
	}
}

func TestParseBacklogExpiry(t *testing.T) {
	for input, want := range map[string]time.Duration{"7d": 7 * 24 * time.Hour, "12h": 12 * time.Hour, "90s": 90 * time.Second} {
		got, err := parseBacklogExpiry(input)
		if err != nil || got != want {
			t.Errorf("parseBacklogExpiry(%q)=%v, %v; want %v", input, got, err, want)
		}
	}
	for _, input := range []string{"", "0d", "1.5d", "500000d", "500ms"} {
		if _, err := parseBacklogExpiry(input); err == nil {
			t.Errorf("parseBacklogExpiry(%q) succeeded", input)
		}
	}
}

const (
	queuedSecretName   = "Secret billing fix"
	queuedSecretPrompt = "repair the billing export"
	queuedSecretError  = "launch broke in /private/billing"
)

func goalQueueTask(status domain.BacklogTaskStatus, project, session string) domain.BacklogTask {
	task := domain.BacklogTask{
		ID: "task-7f3a", ProjectID: domain.ProjectID(project), Name: queuedSecretName, Prompt: queuedSecretPrompt,
		Status: status, OriginTurnID: "t1", ErrorMessage: queuedSecretError,
	}
	if session != "" {
		id := domain.SessionID(session)
		task.SessionID = &id
	}
	return task
}

// tokenGoalDaemon answers as a host does to an agent token: the queue and the
// decision ledger are refused, and only the task route can read them. repo-w9 is
// in a project the token does not cover.
func tokenGoalDaemon(t *testing.T, queued ...domain.BacklogTask) *taskDaemon {
	t.Helper()
	d := teamDaemon(t, teamTurn("t1", "completed"), "", "", "")
	const unlisted = `{"error":"forbidden","code":"GRANT_REFUSED","message":"no catalog entry","details":{"reason":"not_in_catalog"}}`
	d.set("GET /api/v1/decisions", 403, unlisted)
	d.set("GET /api/v1/backlog", 403, unlisted)
	d.set("GET /api/v1/sessions/repo-w9", 403, `{"error":"forbidden","code":"GRANT_REFUSED","message":"limited","details":{"reason":"project"}}`)
	d.taskRoute = true
	d.ledger = func(context.Context, []string, []string) ([]domain.StaffingCall, error) { return nil, nil }
	// It returns every task, as the store does for an empty turn list.
	d.queue = func(context.Context, []string) ([]domain.BacklogTask, error) { return queued, nil }
	return d
}

func requireStatusOnly(t *testing.T, out string) {
	t.Helper()
	for _, hidden := range []string{queuedSecretName, queuedSecretPrompt, queuedSecretError, "task-7f3a", "repo-w9", "1 queued"} {
		if strings.Contains(out, hidden) {
			t.Fatalf("a token caller read %q:\n%s", hidden, out)
		}
	}
}

func TestTaskStatusCountsQueuedWorkersForATokenCaller(t *testing.T) {
	orch, withW1 := []string{"repo-orch"}, []string{"repo-orch", "repo-w1"}
	otherTurn := goalQueueTask(domain.BacklogQueued, "repo", "")
	otherTurn.OriginTurnID = "t9"
	for _, tc := range []struct {
		name         string
		task         domain.BacklogTask
		workerState  string
		want, reason string
		sessions     []string
	}{
		{name: "queued by another turn", task: otherTurn, want: taskStatusDone, sessions: orch},
		{name: "still queued", task: goalQueueTask(domain.BacklogQueued, "repo", ""), want: taskStatusRunning, reason: "queued work", sessions: orch},
		{name: "starting", task: goalQueueTask(domain.BacklogStarting, "repo", ""), want: taskStatusRunning, reason: "queued work", sessions: orch},
		{name: "queued into another project", task: goalQueueTask(domain.BacklogQueued, "other", ""), want: taskStatusRunning, reason: "queued work", sessions: orch},
		{name: "started after waiting", task: goalQueueTask(domain.BacklogRunning, "repo", "repo-w1"), workerState: "running", want: taskStatusRunning, reason: "repo-w1 (running)", sessions: withW1},
		{name: "started and finished", task: goalQueueTask(domain.BacklogFinished, "repo", "repo-w1"), want: taskStatusDone, reason: "1 worker(s) finished", sessions: withW1},
		{name: "started outside the token's projects", task: goalQueueTask(domain.BacklogRunning, "other", "repo-w9"), want: taskStatusRunning, reason: "queued work", sessions: orch},
		{name: "ended outside the token's projects", task: goalQueueTask(domain.BacklogFinished, "other", "repo-w9"), want: taskStatusDone, sessions: orch},
		{name: "failed to launch", task: goalQueueTask(domain.BacklogFailed, "repo", ""), want: taskStatusFailed, reason: "a queued worker did not start", sessions: orch},
		{name: "expired", task: goalQueueTask(domain.BacklogExpired, "repo", ""), want: taskStatusFailed, reason: "a queued worker did not start", sessions: orch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := tokenGoalDaemon(t, tc.task)
			if tc.workerState != "" {
				d.set("GET /api/v1/sessions/repo-w1/conversation", 200, `{"turns":[{"id":"w1t","state":"`+tc.workerState+`"}]}`)
			}
			out, _, _ := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orch:t1", "--json")
			got := taskJSON(t, out)
			if got.Status != tc.want || !strings.Contains(got.Reason, tc.reason) || !slices.Equal(got.SessionIDs, tc.sessions) {
				t.Fatalf("status = %+v, want %s (%q) with %v", got, tc.want, tc.reason, tc.sessions)
			}
			requireStatusOnly(t, out)
		})
	}
}

func TestTaskStartWaitAgreesWithStatusForATokenCaller(t *testing.T) {
	d := tokenGoalDaemon(t, goalQueueTask(domain.BacklogQueued, "repo", ""))
	d.set("POST /api/v1/orchestrators", 201, `{"orchestrator":{"id":"repo-orch","projectId":"repo"}}`)
	d.set("POST /api/v1/sessions/repo-orch/conversation/messages", 202, `{"turnId":"t1","state":"queued","duplicate":false}`)
	for _, args := range [][]string{
		{"task", "start", "fix calc", "--project", "repo", "--wait", "--json"},
		{"task", "status", "repo-orch:t1", "--json"},
		{"task", "wait", "repo-orch:t1", "--json"},
	} {
		out, errOut, err := executeCLI(t, fakeClockDeps(), args...)
		got := taskJSON(t, out)
		if err != nil || got.Status != taskStatusRunning || !strings.Contains(got.Reason, "queued work") {
			t.Fatalf("%v = %+v, %v (%s), want running while a worker is queued", args[:2], got, err, errOut)
		}
		requireStatusOnly(t, out)
	}
}

// A queued worker that started outside the token's projects shows as open or
// done only: the answer is the one an unstarted task, then no task, would give.
func TestTaskStatusHidesAQueuedWorkerOutsideTheTokensProjects(t *testing.T) {
	answer := func(queued ...domain.BacklogTask) string {
		t.Helper()
		tokenGoalDaemon(t, queued...)
		out, errOut, err := executeCLI(t, fakeClockDeps(), "task", "status", "repo-orch:t1", "--json")
		if err != nil {
			t.Fatalf("status = %v (%s)", err, errOut)
		}
		return out
	}
	for _, tc := range []struct {
		name          string
		outside, like []domain.BacklogTask
		want          string
	}{
		{name: "running", want: taskStatusRunning, outside: []domain.BacklogTask{goalQueueTask(domain.BacklogRunning, "other", "repo-w9")}, like: []domain.BacklogTask{goalQueueTask(domain.BacklogQueued, "repo", "")}},
		{name: "ended", want: taskStatusDone, outside: []domain.BacklogTask{goalQueueTask(domain.BacklogFinished, "other", "repo-w9")}},
	} {
		got, want := answer(tc.outside...), answer(tc.like...)
		if got != want || taskJSON(t, got).Status != tc.want {
			t.Errorf("%s: answer = %s want %s like %s", tc.name, got, tc.want, want)
		}
	}
}

// The same over the daemon's own router and grant check, with a real token.
func TestTaskStatusForARealTokenCountsAQueuedWorker(t *testing.T) {
	ctx := context.Background()
	cfg := setConfigEnv(t)
	store := sqlitetest.MustOpen(t)
	at := time.Now().UTC().Add(-time.Hour)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(store.UpsertProject(ctx, domain.ProjectRecord{ID: "repo", Path: t.TempDir(), RegisteredAt: at}))
	orch, err := store.CreateSession(ctx, domain.SessionRecord{
		ProjectID: "repo", Kind: domain.KindOrchestrator, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeChat,
		ProvisionState: domain.SessionProvisionProvisioning, CreatedAt: at, UpdatedAt: at,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: at},
	})
	must(err)
	conv, err := store.CreateConversation(ctx, "conv", domain.ConversationScopeProject, "repo", orch.ID, at)
	must(err)
	_, err = store.AppendUserMessage(ctx, conv.ID, orch.ID, "", domain.ConversationMessage{
		ID: "message", Role: domain.MessageRoleUser, Origin: domain.MessageOriginAutomation, Text: "goal",
	}, "goal-turn", at)
	must(err)
	must(store.SettleTurnByID(ctx, "goal-turn", domain.TurnStateCompleted, "", at))
	_, err = store.SetSessionProvisionState(ctx, orch.ID, domain.SessionProvisionReady, "", at)
	must(err)
	_, err = store.EnqueueBacklogTask(ctx, domain.BacklogTask{
		ID: "task-7f3a", ProjectID: "repo", Name: queuedSecretName, Prompt: queuedSecretPrompt,
		Priority: domain.BacklogNormal, CreatedAt: at, OriginTurnID: "goal-turn",
	})
	must(err)
	registry, err := access.LoadRegistry(filepath.Join(t.TempDir(), "tokens.json"))
	must(err)
	_, secret, err := registry.Create("outside agent", access.Grant{Level: access.LevelRead, Projects: []string{"repo"}}, time.Now())
	must(err)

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
		Access:     registry,
		TaskStatus: daemonTaskStatus,
	}, httpd.ControlDeps{})
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	writeRunFileFor(t, cfg, server)
	clearCallerEnv(t)
	t.Setenv("AO_TOKEN", secret)

	out, errOut, err := executeCLI(t, fakeClockDeps(), "task", "ls", "--project", "repo")
	if ExitCode(err) != 5 {
		t.Fatalf("task ls = %v %q %q, want the token refused the queue", err, out, errOut)
	}
	for _, verb := range []string{"status", "wait"} {
		out, errOut, err = executeCLI(t, fakeClockDeps(), "task", verb, string(orch.ID)+":goal-turn", "--json")
		got := taskJSON(t, out)
		if err != nil || got.Status != taskStatusRunning || !strings.Contains(got.Reason, "queued work") {
			t.Fatalf("task %s = %+v, %v (%s), want running while a worker is queued", verb, got, err, errOut)
		}
		requireStatusOnly(t, out)
	}
}

// When the service cannot read for a token caller, the command must not fall
// back to its own refused read and call the queue empty.
func TestTaskStatusForATokenCallerIsNotDoneWhenTheServiceReadFails(t *testing.T) {
	for name, fail := range map[string]func(*taskDaemon){
		"queue": func(d *taskDaemon) {
			d.queue = func(context.Context, []string) ([]domain.BacklogTask, error) {
				return nil, errors.New("disk I/O error")
			}
		},
		"decisions": func(d *taskDaemon) {
			d.ledger = func(context.Context, []string, []string) ([]domain.StaffingCall, error) {
				return nil, errors.New("disk I/O error")
			}
		},
	} {
		for _, verb := range [][]string{{"status"}, {"wait"}, {"wait", "--until", "done"}} {
			t.Run(name+" "+strings.Join(verb, " "), func(t *testing.T) {
				d := tokenGoalDaemon(t, goalQueueTask(domain.BacklogQueued, "repo", ""))
				fail(d)
				out, errOut, err := executeCLI(t, fakeClockDeps(), append(append([]string{"task"}, verb...), "repo-orch:t1", "--json")...)
				got := taskJSON(t, out)
				if err == nil || got.Status == taskStatusDone || !strings.Contains(got.Reason, "disk I/O error") {
					t.Fatalf("%v = %+v, %v (%s), want the failed read reported", verb, got, err, errOut)
				}
				requireStatusOnly(t, out)
			})
		}
	}
}
