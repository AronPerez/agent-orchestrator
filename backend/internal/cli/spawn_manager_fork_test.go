package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

const spawnManagerCapabilities = `{"capabilities":["automation-authored","host-qualified-parent","spawn-manager"]}`

// spawnManagerServer answers a spawn and records the start requests. Empty capabilities answer 404.
func spawnManagerServer(t *testing.T, capabilities string, starts *[]map[string]any) {
	t.Helper()
	cfg := setConfigEnv(t)
	server := taskServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/demo":
			_, _ = io.WriteString(w, `{"project":{"id":"demo","config":{"worker":{"agent":"codex"}}}}`)
		case r.URL.Path == "/api/v1/coordination/capabilities" && capabilities != "":
			_, _ = io.WriteString(w, capabilities)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/sessions":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			*starts = append(*starts, body)
			_, _ = io.WriteString(w, `{"session":{"id":"demo-9","status":"working","displayName":"worker","provisionState":"ready","managerSessionId":"demo-4"}}`)
		default:
			http.NotFound(w, r)
		}
	})
	writeRunFileFor(t, cfg, server)
}

func runSpawn(t *testing.T, extra ...string) (string, error) {
	t.Helper()
	out, _, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, spawnArgs("demo", extra...)...)
	return out, err
}

func TestSpawnNamesTheManager(t *testing.T) {
	var starts []map[string]any
	spawnManagerServer(t, spawnManagerCapabilities, &starts)
	t.Setenv("AO_SESSION_ID", "demo-2")
	out, err := runSpawn(t, "--manager", "demo-4")
	if err != nil || !strings.HasSuffix(strings.TrimSpace(out), "reports to demo-4") {
		t.Fatalf("out = %q, err = %v", out, err)
	}
	if len(starts) != 1 || starts[0]["managerSessionId"] != "demo-4" || starts[0]["parentSessionId"] != "demo-2" {
		t.Fatalf("starts = %v", starts)
	}
	if out, err = runSpawn(t, "--manager", "demo-4", "--json"); err != nil || !strings.Contains(out, `"managerSessionId": "demo-4"`) {
		t.Fatalf("json = %q, err = %v", out, err)
	}
	if out, err = runSpawn(t); err != nil || strings.Contains(out, "reports to") {
		t.Fatalf("without a manager: out = %q, err = %v", out, err)
	}
	if _, sent := starts[2]["managerSessionId"]; sent {
		t.Fatalf("without a manager the request has one: %v", starts[2])
	}
}

func TestSpawnManagerNeedsAServiceThatKnowsIt(t *testing.T) {
	for name, capabilities := range map[string]string{
		"without the capability": `{"capabilities":["automation-authored","host-qualified-parent"]}`,
		"without the route":      "",
	} {
		var starts []map[string]any
		spawnManagerServer(t, capabilities, &starts)
		if _, err := runSpawn(t, "--manager", "demo-4"); err == nil || !strings.Contains(err.Error(), "too old for --manager, so nothing was started") {
			t.Errorf("%s: err = %v", name, err)
		}
		if _, err := runSpawn(t); err != nil {
			t.Errorf("%s: a plain start failed: %v", name, err)
		}
		if len(starts) != 1 {
			t.Errorf("%s: %d starts, want only the plain one", name, len(starts))
		}
	}
}

func TestSpawnManagerRefusesWhatCannotHaveOne(t *testing.T) {
	var starts []map[string]any
	spawnManagerServer(t, spawnManagerCapabilities, &starts)
	for want, extra := range map[string][]string{
		"--manager cannot be used with --queue or --queue-if-full": {"--manager", "demo-4", "--queue"},
		"--manager cannot be used with --queue":                    {"--manager", "demo-4", "--queue-if-full"},
		"--manager is supported for worker sessions only":          {"--manager", "demo-4", "--kind", "orchestrator"},
		"--manager needs a session id":                             {"--manager", " "},
	} {
		if _, err := runSpawn(t, extra...); err == nil || ExitCode(err) != 2 || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: err = %v, want %q", extra, err, want)
		}
	}
	if len(starts) != 0 {
		t.Errorf("refused starts reached the service: %v", starts)
	}
}

// The other computer knows this session by no id, but may have a session of its own with the same one.
func TestSpawnOnAnotherComputerCannotReportToThisSession(t *testing.T) {
	t.Setenv("AO_SESSION_ID", "demo-2")
	for manager, allowed := range map[string]bool{"demo-2": false, "demo-4": true} {
		starts := 0
		configureSavedHost(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v1/identity" {
				writeSavedHostIdentity(t, w, r)
				return
			}
			requireSavedHostRequest(t, r)
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/api/v1/projects/demo":
				_, _ = io.WriteString(w, `{"status":"ok","project":{"id":"demo","name":"Demo","kind":"single-repo"}}`)
			case "/api/v1/coordination/capabilities":
				_, _ = io.WriteString(w, spawnManagerCapabilities)
			case "/api/v1/sessions":
				starts++
				_, _ = io.WriteString(w, `{"session":{"id":"demo-9","status":"idle","displayName":"worker"}}`)
			default:
				http.NotFound(w, r)
			}
		}))
		out, _, err := executeCLI(t, Deps{}, spawnArgs("demo", "--host", testSavedHostLabel, "--agent", "codex", "--manager", manager)...)
		if allowed {
			if err != nil || starts != 1 || !strings.HasSuffix(strings.TrimSpace(out), "on desk (h_desk), reports to demo-4") {
				t.Errorf("manager %s: out = %q, starts = %d, err = %v", manager, out, starts, err)
			}
		} else if err == nil || starts != 0 || !strings.Contains(err.Error(), "is on this computer") {
			t.Errorf("manager %s: starts = %d, err = %v", manager, starts, err)
		}
	}
}
