package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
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
