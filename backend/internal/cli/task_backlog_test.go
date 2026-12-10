package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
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
