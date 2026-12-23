package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/claudecode"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/codex"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/observe/activity"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

// terminalTaskLab joins `ao hooks`, the daemon's routes, lifecycle, storage and `ao task status`.
type terminalTaskLab struct {
	t        *testing.T
	store    *sqlite.Store
	manager  *lifecycle.Manager
	id       domain.SessionID
	harness  domain.AgentHarness
	snapshot ports.NativeSessionSnapshot
}

func newTerminalTaskLab(t *testing.T, harness domain.AgentHarness) *terminalTaskLab {
	t.Helper()
	ctx := context.Background()
	cfg := setConfigEnv(t)
	store := sqlitetest.MustOpen(t)
	start := time.Now().UTC().Add(-time.Hour).Truncate(time.Millisecond)
	workspace := t.TempDir()
	if err := store.UpsertProject(ctx, domain.ProjectRecord{ID: "repo", Path: workspace, RegisteredAt: start}); err != nil {
		t.Fatal(err)
	}
	rec, err := store.CreateSession(ctx, domain.SessionRecord{
		ProjectID: "repo", Kind: domain.KindOrchestrator, Harness: harness, Mode: domain.SessionModeTUI,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: start}, CreatedAt: start, UpdatedAt: start,
		Metadata: domain.SessionMetadata{
			WorkspacePath: workspace, RuntimeHandleID: "pane", RuntimeLaunchID: "launch",
			AgentSessionID: "thread", AgentSessionIDLaunchID: "launch", NativeIdentityObservedAt: start,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	lab := &terminalTaskLab{t: t, store: store, manager: lifecycle.New(store, nil), id: rec.ID, harness: harness,
		snapshot: ports.NativeSessionSnapshot{AgentSessionID: "thread", WorkspacePath: workspace, StartedAt: start}}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	router := httpd.NewRouterWithControl(config.Config{}, log, nil, httpd.APIDeps{
		Activity:      lab.manager,
		Conversations: chatsvc.New(chatsvc.Options{Store: store, Sessions: store}),
	}, httpd.ControlDeps{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions/"+string(rec.ID) {
			got := lab.record()
			_ = json.NewEncoder(w).Encode(map[string]any{"session": map[string]any{
				"id": got.ID, "harness": got.Harness, "mode": got.Mode, "provisionState": "ready",
				"activity": map[string]any{"state": got.Activity.State, "lastActivityAt": got.Activity.LastActivityAt},
			}})
			return
		}
		router.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	writeRunFileFor(t, cfg, server)
	clearCallerEnv(t)
	t.Setenv("AO_SESSION_ID", string(rec.ID))
	t.Setenv("AO_RUNTIME_LAUNCH_ID", "launch")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "")
	t.Setenv("CLAUDE_PID", "")
	return lab
}

func (l *terminalTaskLab) record() domain.SessionRecord {
	rec, _, err := l.store.GetSession(context.Background(), l.id)
	if err != nil {
		l.t.Error(err)
	}
	return rec
}

func (l *terminalTaskLab) hook(event string, payload map[string]string) {
	l.t.Helper()
	payload["session_id"] = "thread"
	body, err := json.Marshal(payload)
	if err != nil {
		l.t.Fatal(err)
	}
	deps := Deps{In: strings.NewReader(string(body)), ProcessAlive: func(int) bool { return true }}
	if _, stderr, err := executeCLI(l.t, deps, "hooks", string(l.harness), event); err != nil || stderr != "" {
		l.t.Fatalf("hooks %s: %v %s", event, err, stderr)
	}
}

// goal is the task id `ao task start` would print for message, sent now.
func (l *terminalTaskLab) goal(message string) taskID {
	canonical := canonicalBrief(message)
	return taskID{session: string(l.id), turn: fmt.Sprintf("%s%d-%d-%s", terminalTaskTurnPrefix, time.Now().UnixMilli(), len(canonical), briefHash(canonical))}
}

func (l *terminalTaskLab) status(id taskID) string {
	l.t.Helper()
	out, _, _ := executeCLI(l.t, Deps{ProcessAlive: func(int) bool { return true }}, "task", "status", id.String(), "--json")
	status, _ := decodeTaskResult(l.t, out)["status"].(string)
	return status
}

// latestStatus is how an orchestrator's task reads this session as one of its workers.
func (l *terminalTaskLab) latestStatus() string {
	l.t.Helper()
	turns, err := l.store.ListTerminalTurns(context.Background(), l.id)
	if err != nil {
		l.t.Fatal(err)
	}
	rec := l.record()
	sess := taskSession{ID: string(l.id)}
	sess.Activity.State, sess.Activity.LastActivityAt = string(rec.Activity.State), rec.Activity.LastActivityAt
	return evaluateTerminalHistory(sess, &taskTerminalHistory{turns: turns}, taskID{session: string(l.id), latest: true}, time.Now()).status
}

func (l *terminalTaskLab) requireUnclaimed() {
	l.t.Helper()
	if meta := l.record().Metadata; meta.LatestUserPrompt != "" || meta.LatestAssistantUpdate != "" {
		l.t.Fatalf("latest prompt %q and reply %q, want the session's turn in neither", meta.LatestUserPrompt, meta.LatestAssistantUpdate)
	}
}

type nativeTaskAgent struct {
	ports.Agent
	lab *terminalTaskLab
}

type nativeTaskAgents struct{ agent nativeTaskAgent }

func (r nativeTaskAgents) Agent(domain.AgentHarness) (ports.Agent, bool) { return r.agent, true }

func (a nativeTaskAgent) ObserveNativeSessions(context.Context, string) ([]ports.NativeSessionSnapshot, bool, error) {
	return []ports.NativeSessionSnapshot{a.lab.snapshot}, true, nil
}

type interruptReaders struct{}

func (interruptReaders) Agent(harness domain.AgentHarness) (ports.Agent, bool) {
	if harness == domain.HarnessCodex {
		return codex.New(), true
	}
	return claudecode.New(), true
}

func TestTerminalTaskStatusFollowsAGoalSentAfterAnInterrupt(t *testing.T) {
	agents := []struct {
		harness domain.AgentHarness
		file    string
		marker  string
	}{
		{domain.HarnessClaudeCode, "thread.jsonl", `{"type":"user","isSidechain":false,"timestamp":%q,"message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user]"}]}}`},
		{domain.HarnessCodex, "rollout-2026-12-23T10-00-00-thread.jsonl", `{"timestamp":%q,"type":"event_msg","payload":{"type":"turn_aborted","reason":"interrupted"}}`},
	}
	for _, agent := range agents {
		for _, sender := range []string{"another session", "a person"} {
			t.Run(string(agent.harness)+" then a goal from "+sender, func(t *testing.T) {
				lab := newTerminalTaskLab(t, agent.harness)
				transcript := filepath.Join(t.TempDir(), agent.file)
				if err := os.WriteFile(transcript, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				prompt := func(text string) {
					t.Helper()
					lab.hook("user-prompt-submit", map[string]string{"prompt": text, "transcript_path": transcript})
				}
				stopped := lab.goal("read the importer")
				prompt("read the importer")
				time.Sleep(2 * time.Millisecond)
				marker := fmt.Sprintf(agent.marker, time.Now().UTC().Format(time.RFC3339Nano)) + "\n"
				if err := os.WriteFile(transcript, []byte(marker), 0o600); err != nil {
					t.Fatal(err)
				}
				// A new observer each time, as after a daemon restart: it reads the old interrupt again.
				poll := func() {
					t.Helper()
					observer := activity.NewTurnFailureObserver(lab.store, lab.manager, interruptReaders{}, activity.TurnFailureConfig{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
					if err := observer.Poll(context.Background()); err != nil {
						t.Fatal(err)
					}
				}
				poll()
				if got := lab.record().Activity.State; got != domain.ActivityIdle {
					t.Fatalf("activity after the interrupt = %s, want idle", got)
				}

				time.Sleep(2 * time.Millisecond)
				goal, message := "add an exporter", "add an exporter"
				if sender == "another session" {
					goal = "[from repo-2] add an exporter"
					message = domain.WrapSessionDelivery("session-send:1", goal)
				}
				id := lab.goal(goal)
				prompt(message)
				poll()
				if got := lab.status(id); got != taskStatusRunning {
					t.Fatalf("status of the next goal during its turn = %s, want running", got)
				}
				lab.hook("stop", map[string]string{"last_assistant_message": "exported"})
				if got := lab.status(id); got != taskStatusDone {
					t.Fatalf("status of the next goal = %s, want done", got)
				}
				if got := lab.status(stopped); got != taskStatusNeedsInput {
					t.Fatalf("status of the interrupted goal = %s, want needs_input", got)
				}
			})
		}
	}
}

func TestTerminalTaskStatusFollowsAGoalASessionSent(t *testing.T) {
	short := "[from repo-2] add a retry to the importer"
	long := "[from repo-2] " + strings.Repeat("read the importer and say what you find. ", 1000) + "then stop"
	envelope := func(message string) string { return domain.WrapSessionDelivery("session-send:1", message) }

	t.Run("hook", func(t *testing.T) {
		lab := newTerminalTaskLab(t, domain.HarnessClaudeCode)
		id := lab.goal(short)
		lab.hook("user-prompt-submit", map[string]string{"prompt": envelope(short)})
		if got := lab.status(id); got != taskStatusRunning {
			t.Fatalf("status during the turn = %s", got)
		}
		lab.hook("stop", map[string]string{"last_assistant_message": "added"})
		if got := lab.status(id); got != taskStatusDone {
			t.Fatalf("status = %s", got)
		}
		lab.requireUnclaimed()
	})

	t.Run("long goal in a pasted block", func(t *testing.T) {
		lab := newTerminalTaskLab(t, domain.HarnessClaudeCode)
		id := lab.goal(long)
		lab.hook("user-prompt-submit", map[string]string{"prompt": "<pasted_content id=\"fb71\">\n" + envelope(long) + "\n</pasted_content id=\"fb71\">"})
		lab.hook("stop", map[string]string{"last_assistant_message": "read"})
		if got := lab.status(id); got != taskStatusDone {
			t.Fatalf("status = %s", got)
		}
	})

	t.Run("stop that repeats the prompt", func(t *testing.T) {
		lab := newTerminalTaskLab(t, domain.HarnessCodex)
		id := lab.goal(short)
		lab.hook("user-prompt-submit", map[string]string{"prompt": envelope(short)})
		lab.hook("stop", map[string]string{"prompt": envelope(short), "prompt_response": "added"})
		if got := lab.status(id); got != taskStatusDone {
			t.Fatalf("status = %s", got)
		}
		turns, err := lab.store.ListTerminalTurns(context.Background(), lab.id)
		if err != nil || len(turns) != 1 || turns[0].AgentResponse != "added" {
			t.Fatalf("turns = %+v, %v", turns, err)
		}
		lab.requireUnclaimed()
	})

	t.Run("agent read from its own files", func(t *testing.T) {
		lab := newTerminalTaskLab(t, domain.HarnessPrimeAgent)
		agents := nativeTaskAgents{agent: nativeTaskAgent{lab: lab}}
		observer := activity.NewNativeSessionObserver(lab.store, lab.manager, agents, activity.NativeSessionConfig{DataDir: t.TempDir(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
		poll := func() {
			t.Helper()
			if err := observer.Poll(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		poll()
		id := lab.goal(long)
		at := time.Now().UTC()
		lab.snapshot.Messages = []ports.NativeMessage{{Text: envelope(long), At: at}, {Assistant: true, Text: "read", At: at.Add(time.Millisecond)}}
		poll()
		if got := lab.status(id); got != taskStatusDone {
			t.Fatalf("status = %s", got)
		}
		lab.requireUnclaimed()
	})

	// A typed message joins the session's open turn, so neither is told apart and neither reads done.
	for _, order := range []string{"sent after the session's turn began", "sent just before it"} {
		t.Run("typed goal "+order, func(t *testing.T) {
			lab := newTerminalTaskLab(t, domain.HarnessClaudeCode)
			typed := "add an exporter"
			early := lab.goal(typed)
			session := lab.goal(short)
			lab.hook("user-prompt-submit", map[string]string{"prompt": envelope(short)})
			id := early
			if order == "sent after the session's turn began" {
				time.Sleep(2 * time.Millisecond)
				id = lab.goal(typed)
			}
			lab.hook("user-prompt-submit", map[string]string{"prompt": typed})
			lab.hook("stop", map[string]string{"last_assistant_message": "both handled"})
			if got := lab.status(id); got != taskStatusStarting {
				t.Fatalf("typed goal = %s, want unconfirmed", got)
			}
			if got := lab.status(session); got != taskStatusStarting {
				t.Fatalf("session's goal = %s, want unconfirmed", got)
			}
		})
	}

	t.Run("new message to a finished worker", func(t *testing.T) {
		lab := newTerminalTaskLab(t, domain.HarnessClaudeCode)
		lab.hook("user-prompt-submit", map[string]string{"prompt": "add a retry"})
		lab.hook("stop", map[string]string{"last_assistant_message": "added"})
		lab.hook("user-prompt-submit", map[string]string{"prompt": envelope("[from repo-orchestrator] add a test too")})
		if got := lab.latestStatus(); got != taskStatusRunning {
			t.Fatalf("latest turn = %s, want running", got)
		}
		lab.hook("stop", map[string]string{"last_assistant_message": "tested"})
		if got := lab.latestStatus(); got != taskStatusDone {
			t.Fatalf("latest turn = %s, want done", got)
		}
	})
}
