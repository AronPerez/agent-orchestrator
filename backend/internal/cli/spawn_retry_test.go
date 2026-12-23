package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// retryServer records the body of every start request, direct or queued.
func retryServer(t *testing.T, session string, bodies *[]map[string]any) {
	t.Helper()
	cfg := setConfigEnv(t)
	server := taskServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/projects/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/projects/")
			_, _ = io.WriteString(w, `{"project":{"id":"`+id+`","config":{"worker":{"agent":"codex"}}}}`)
		case r.Method == http.MethodPost:
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode %s: %v", r.URL.Path, err)
			}
			*bodies = append(*bodies, body)
			if strings.HasSuffix(r.URL.Path, "/backlog") {
				_, _ = io.WriteString(w, `{"task":{"id":"task-1","projectId":"demo","status":"queued"},"position":1}`)
				return
			}
			_, _ = io.WriteString(w, `{"session":`+session+`}`)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	})
	writeRunFileFor(t, cfg, server)
}

func spawnArgs(project string, extra ...string) []string {
	return append([]string{"spawn", "--skip-agent-check", "--project", project, "--name", "worker", "--prompt", "fix it"}, extra...)
}

const startedSession = `{"id":"demo-9","status":"working","displayName":"worker","provisionState":"ready"}`

// The daemon keeps one namespace of start request ids for all projects, so the
// command scopes the retry id to the project before sending it.
func TestSpawnRequestIDNamesADirectStartPerProject(t *testing.T) {
	var bodies []map[string]any
	retryServer(t, startedSession, &bodies)
	for _, args := range [][]string{
		spawnArgs("demo", "--request-id", "r1"),
		spawnArgs("demo", "--request-id", "r1"),
		spawnArgs("other", "--request-id", "r1"),
		spawnArgs("demo", "--request-id", "r2"),
		spawnArgs("demo"),
	} {
		if _, errOut, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, args...); err != nil {
			t.Fatalf("%v: %v %s", args, err, errOut)
		}
	}
	if len(bodies) != 5 {
		t.Fatalf("start requests = %d, want 5", len(bodies))
	}
	key := func(i int) string { value, _ := bodies[i]["clientRequestId"].(string); return value }
	if key(0) == "" || len(key(0)) > 128 || key(1) != key(0) {
		t.Fatalf("keys %q and %q, want the same usable key for a rerun", key(0), key(1))
	}
	if key(2) == key(0) || key(3) == key(0) {
		t.Fatalf("keys %q, %q, %q: want another project and another id to differ", key(0), key(2), key(3))
	}
	if _, sent := bodies[4]["clientRequestId"]; sent {
		t.Fatalf("a start without an id sent one: %v", bodies[4])
	}
}

func TestSpawnRequestIDGoesToTheQueue(t *testing.T) {
	var bodies []map[string]any
	retryServer(t, startedSession, &bodies)
	for _, args := range [][]string{
		spawnArgs("demo", "--queue", "--request-id", "r1"),
		spawnArgs("demo", "--queue-if-full", "--request-id", "r1"),
		spawnArgs("demo", "--queue"),
	} {
		if _, errOut, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, args...); err != nil {
			t.Fatalf("%v: %v %s", args, err, errOut)
		}
	}
	if len(bodies) != 3 || bodies[0]["clientRequestId"] != "r1" || bodies[1]["clientRequestId"] != "r1" {
		t.Fatalf("queue requests = %v, want the id on both", bodies)
	}
	if _, sent := bodies[2]["clientRequestId"]; sent {
		t.Fatalf("a queued start without an id sent one: %v", bodies[2])
	}
}

// A retry can find that the first worker already ran and ended.
func TestSpawnRequestIDReportsAWorkerThatAlreadyEnded(t *testing.T) {
	for _, session := range []string{
		`{"id":"demo-9","status":"terminated","displayName":"worker","provisionState":"ready","isTerminated":true}`,
		`{"id":"demo-9","status":"terminated","displayName":"worker","isTerminated":true}`,
	} {
		var bodies []map[string]any
		retryServer(t, session, &bodies)
		out, errOut, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, spawnArgs("demo", "--request-id", "r1")...)
		if err != nil || !strings.Contains(out, `spawned session demo-9 "worker" (terminated)`) {
			t.Fatalf("stdout=%q stderr=%q err=%v, want the first worker reported", out, errOut, err)
		}
	}
}

func TestSpawnRequestIDRefusesWhatItCannotRepeatSafely(t *testing.T) {
	for _, extra := range [][]string{
		{"--request-id", ""},
		{"--request-id", " r1"},
		{"--request-id", "r\n1"},
		{"--request-id", strings.Repeat("r", 129)},
		{"--request-id", "r1", "--claim-pr", "42"},
		{"--request-id", "r1", "--kind", "orchestrator"},
	} {
		_, _, err := executeCLI(t, Deps{}, spawnArgs("demo", extra...)...)
		if err == nil || ExitCode(err) != 2 || !strings.Contains(err.Error(), "--request-id") || strings.Contains(err.Error(), "unknown flag") {
			t.Errorf("%q: error = %v, want a usage error about --request-id", extra, err)
		}
	}
}

// A rerun can find a task that will never start: it says so, never "queued".
// A failed one exits 1, as it does on the first run; the others exit 0.
func TestSpawnRequestIDShowsWhatBecameOfAQueuedTask(t *testing.T) {
	for _, tc := range []struct {
		task, want string
		exit       int
	}{
		{`{"id":"task-1","projectId":"demo","status":"removed"}`, "Backlog task task-1 in demo is removed", 0},
		{`{"id":"task-1","projectId":"demo","status":"expired"}`, "Backlog task task-1 in demo is expired", 0},
		{`{"id":"task-1","projectId":"demo","status":"finished","sessionId":"demo-9","name":"worker"}`, "Backlog task task-1 in demo already finished in session demo-9, so nothing was started; use a new --request-id to run it again", 0},
		{`{"id":"task-1","projectId":"demo","status":"failed","errorMessage":"no agent"}`, "Backlog task task-1 in demo is failed: no agent", 1},
		{`{"id":"task-1","projectId":"demo","status":"failed","errorMessage":"no agent","sessionId":"demo-9"}`, "Backlog task task-1 in demo is failed: no agent", 1},
	} {
		for _, mode := range [][]string{{"--queue"}, {"--queue-if-full", "--json"}} {
			cfg := setConfigEnv(t)
			server := taskServer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = io.WriteString(w, `{"project":{"id":"demo","config":{"worker":{"agent":"codex"}}}}`)
					return
				}
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, `{"task":`+tc.task+`}`)
			})
			writeRunFileFor(t, cfg, server)
			out, errOut, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, spawnArgs("demo", append(mode, "--request-id", "r1")...)...)
			if ExitCode(err) != tc.exit {
				t.Fatalf("%s %v: err=%v stderr=%q, want exit %d", tc.task, mode, err, errOut, tc.exit)
			}
			if slices.Contains(mode, "--json") {
				var response backlogTaskEnvelopeDTO
				if err := json.Unmarshal([]byte(out), &response); err != nil || response.Task.Status == "queued" || !strings.Contains(tc.task, `"status":"`+response.Task.Status+`"`) {
					t.Fatalf("%s: json=%q err=%v", tc.task, out, err)
				}
			} else if strings.TrimSpace(out) != tc.want {
				t.Fatalf("%s: stdout=%q, want %q", tc.task, out, tc.want)
			}
		}
	}
}

// A rerun of a start that failed reports that session and its reason.
func TestSpawnRequestIDReportsAFailedStart(t *testing.T) {
	var bodies []map[string]any
	retryServer(t, `{"id":"demo-9","status":"spawning","provisionState":"failed","provisionError":"git worktree add failed"}`, &bodies)
	_, _, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, spawnArgs("demo", "--request-id", "r1")...)
	if err == nil || ExitCode(err) != 1 || !strings.Contains(err.Error(), "demo-9") || !strings.Contains(err.Error(), "git worktree add failed") || len(bodies) != 1 {
		t.Fatalf("error=%v start requests=%d, want the first session's failure", err, len(bodies))
	}
}

func lostReplyServer(t *testing.T, lost string) *httptest.Server {
	t.Helper()
	cfg := setConfigEnv(t)
	server := taskServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method+" "+r.URL.Path == lost:
			if hj, ok := w.(http.Hijacker); ok {
				conn, _, _ := hj.Hijack()
				_ = conn.Close()
			}
		case r.URL.Path == "/api/v1/identity":
			_, _ = io.WriteString(w, `{"hostId":"h_raw","apiVersion":1}`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/projects/"):
			_, _ = io.WriteString(w, `{"project":{"id":"demo","config":{"worker":{"agent":"codex"},"orchestrator":{"agent":"codex"}}}}`)
		case r.Method+" "+r.URL.Path == "POST /api/v1/sessions":
			_, _ = io.WriteString(w, `{"session":{"id":"demo-9","provisionState":"provisioning"}}`)
		case r.URL.Path == "/api/v1/agents/codex/probe":
			_, _ = io.WriteString(w, `{"agent":{"id":"codex","authStatus":"configured"},"supported":true,"installed":true}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	writeRunFileFor(t, cfg, server)
	return server
}

func TestSpawnLostReplySaysWhatIsSafeToDo(t *testing.T) {
	previous := spawnStartPollInterval
	spawnStartPollInterval = time.Millisecond
	t.Cleanup(func() { spawnStartPollInterval = previous })

	for _, tc := range []struct {
		name, lost string
		args       []string
		remote     bool
		want       []string
		never      string
	}{
		{"with a request id", "POST /api/v1/sessions", []string{"--request-id", "r1"}, false,
			[]string{"run the same command again with `--request-id 'r1'`", "does not start a second worker"}, "first"},
		{"without one", "POST /api/v1/sessions", nil, false, []string{"`ao session ls --project demo --include-terminated`"}, "--request-id"},
		{"claiming a pull request", "POST /api/v1/sessions", []string{"--claim-pr", "https://github.com/o/r/pull/4"}, false,
			[]string{"`ao session ls --project demo --include-terminated`"}, "--request-id"},
		{"an orchestrator", "POST /api/v1/sessions", []string{"--kind", "orchestrator"}, false,
			[]string{"`ao session ls --project demo --all --include-terminated`"}, "--request-id"},
		{"queued with a request id", "POST /api/v1/projects/demo/backlog", []string{"--queue", "--request-id", "r1"}, false,
			[]string{"run the same command again with `--request-id 'r1'`", "does not queue a second task"}, "first"},
		{"queued without one", "POST /api/v1/projects/demo/backlog", []string{"--queue"}, false,
			[]string{"`ao task ls --project demo --all`"}, "--request-id"},
		{"on another computer", "POST /api/v1/sessions", []string{"--request-id", "r1"}, true,
			[]string{"`ao session ls --project demo --include-terminated` on the remote daemon at http://", " first, because an older version there may ignore the id", "`--request-id 'r1'`"}, "does not start a second worker"},
		{"while waiting for the start", "GET /api/v1/sessions/demo-9", nil, false,
			[]string{"`ao session get demo-9`", "do not spawn again"}, "--request-id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AO_SESSION_ID", "")
			server := lostReplyServer(t, tc.lost)
			args := spawnArgs("demo", tc.args...)
			if tc.remote {
				t.Setenv("AO_TOKEN", "raw-url-secret")
				args = append(args, "--url", server.URL)
			}
			_, _, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, args...)
			if ExitCode(err) != 1 {
				t.Fatalf("exit = %d (%v), want 1", ExitCode(err), err)
			}
			hint := hintFor(err)
			for _, want := range tc.want {
				if !strings.Contains(hint, want) {
					t.Fatalf("error = %v\nhint = %q, want %q", err, hint, want)
				}
			}
			if strings.Contains(hint, tc.never) {
				t.Fatalf("hint = %q, must not say %q", hint, tc.never)
			}
		})
	}
}

func TestTaskStartLostReplyOnAnotherComputerChecksEndedSessionsFirst(t *testing.T) {
	server := lostReplyServer(t, "POST /api/v1/orchestrators/delegate")
	t.Setenv("AO_TOKEN", "raw-url-secret")
	t.Setenv("AO_SESSION_ID", "")
	out, _, _ := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }},
		"task", "start", "fix calc", "--project", "demo", "--worker", "--json", "--url", server.URL)
	fix, _ := decodeTaskResult(t, out)["fix"].(string)
	if !strings.Contains(fix, "`ao session ls --project demo --include-terminated` on the remote daemon at http://") {
		t.Fatalf("output = %s", out)
	}
}

func TestSpawnThatNeverReachedTheDaemonGivesNoRepeatAdvice(t *testing.T) {
	setConfigEnv(t)
	_, _, err := executeCLI(t, Deps{}, spawnArgs("demo", "--request-id", "r1")...)
	if err == nil || strings.Contains(err.Error()+hintFor(err), "--request-id") || strings.Contains(err.Error(), "could not confirm") {
		t.Fatalf("error = %v, hint = %q", err, hintFor(err))
	}
}

func TestRefusedRequestIDIsNamedByItsFlag(t *testing.T) {
	spawn := func(extra ...string) []string { return spawnArgs("demo", append(extra, "--request-id", "r1")...) }
	start := func(extra ...string) []string {
		return append([]string{"task", "start", "fix calc", "--project", "demo", "--request-id", "r1"}, extra...)
	}
	for _, tc := range []struct {
		name, code, message string
		args                []string
		want                string
	}{
		{"spawn", "CLIENT_REQUEST_CONFLICT", "clientRequestId belongs to a different task", spawn(), "so no session was started"},
		{"queued spawn", "BACKLOG_REQUEST_CONFLICT", "That request id already belongs to backlog task task-1, which asks for other work. Use a new id.", spawn("--queue"), "backlog task task-1"},
		{"task to the orchestrator", "CHAT_MESSAGE_IDEMPOTENCY_CONFLICT", "clientMessageId belongs to a different message", start(), "so the task was not sent"},
		{"task to a worker", "CLIENT_REQUEST_CONFLICT", "clientRequestId belongs to a different task", start("--worker"), "so no worker was started"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := setConfigEnv(t)
			server := taskServer(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/demo":
					_, _ = io.WriteString(w, `{"project":{"id":"demo","config":{"worker":{"agent":"codex"}}}}`)
				case r.URL.Path == "/api/v1/agents/codex/probe":
					_, _ = io.WriteString(w, `{"agent":{"id":"codex","authStatus":"configured"},"supported":true,"installed":true}`)
				case r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions":
					_, _ = io.WriteString(w, `{"sessions":[]}`)
				case r.URL.Path == "/api/v1/orchestrators":
					_, _ = io.WriteString(w, `{"orchestrator":{"id":"demo-1"}}`)
				case r.URL.Path == "/api/v1/sessions/demo-1":
					_, _ = io.WriteString(w, `{"session":{"id":"demo-1","harness":"codex","mode":"chat","provisionState":"ready"}}`)
				default:
					w.WriteHeader(http.StatusConflict)
					_, _ = io.WriteString(w, `{"error":"conflict","code":"`+tc.code+`","message":"`+tc.message+`","details":{"taskId":"task-1"}}`)
				}
			})
			writeRunFileFor(t, cfg, server)
			out, _, err := executeCLI(t, fakeClockDeps(), tc.args...)
			if ExitCode(err) != 1 {
				t.Fatalf("exit = %d (%v), want 1", ExitCode(err), err)
			}
			said := out + err.Error()
			for _, want := range []string{"--request-id 'r1'", tc.want, "(" + tc.code + ")"} {
				if !strings.Contains(said, want) {
					t.Fatalf("output = %q, want %q", said, want)
				}
			}
			if strings.Contains(said, "clientMessageId") || strings.Contains(said, "clientRequestId") {
				t.Fatalf("output names an internal field: %q", said)
			}
		})
	}
}

func TestClearerAdviceKeepsExitCodesErrorCodesAndJSON(t *testing.T) {
	queued := func(t *testing.T, status int, body string, extra ...string) (string, error) {
		cfg := setConfigEnv(t)
		t.Setenv("AO_SESSION_ID", "")
		server := taskServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_, _ = io.WriteString(w, `{"project":{"id":"demo","config":{"worker":{"agent":"codex"}}}}`)
				return
			}
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		})
		writeRunFileFor(t, cfg, server)
		args := spawnArgs("demo", append([]string{"--queue", "--request-id", "r1", "--json"}, extra...)...)
		out, _, err := executeCLIRoot(t, Deps{ProcessAlive: func(int) bool { return true }}, args...)
		return out, err
	}

	t.Run("finished queued start", func(t *testing.T) {
		out, err := queued(t, http.StatusOK, `{"task":{"id":"task-1","projectId":"demo","status":"finished","sessionId":"demo-9","name":"worker"}}`)
		want := `{
  "task": {
    "id": "task-1",
    "projectId": "demo",
    "name": "worker",
    "prompt": "",
    "priority": "",
    "status": "finished",
    "sessionId": "demo-9",
    "attemptCount": 0,
    "createdBy": "",
    "createdAt": "0001-01-01T00:00:00Z",
    "updatedAt": "0001-01-01T00:00:00Z"
  },
  "position": 0
}
`
		if err != nil || out != want {
			t.Fatalf("error=%v output=%q, want %q", err, out, want)
		}
	})

	printed := func(t *testing.T, err error) cliErrorBody {
		var buf strings.Builder
		PrintError(&buf, err)
		var envelope struct {
			Error cliErrorBody `json:"error"`
		}
		if decodeErr := json.Unmarshal([]byte(buf.String()), &envelope); decodeErr != nil {
			t.Fatalf("error output = %q: %v", buf.String(), decodeErr)
		}
		return envelope.Error
	}

	t.Run("refused request id", func(t *testing.T) {
		_, err := queued(t, http.StatusConflict, `{"error":"conflict","code":"BACKLOG_REQUEST_CONFLICT","message":"other work","requestId":"req-7"}`)
		if got := printed(t, err); got.ExitCode != 1 || got.Code != "BACKLOG_REQUEST_CONFLICT" || got.RequestID != "req-7" {
			t.Fatalf("error = %+v", got)
		}
	})

	t.Run("lost reply", func(t *testing.T) {
		t.Setenv("AO_SESSION_ID", "")
		lostReplyServer(t, "POST /api/v1/sessions")
		_, _, err := executeCLIRoot(t, Deps{ProcessAlive: func(int) bool { return true }}, spawnArgs("demo", "--request-id", "r1", "--json")...)
		if got := printed(t, err); got.ExitCode != 1 || got.Code != "" || got.RequestID != "" {
			t.Fatalf("error = %+v", got)
		}
	})
}
