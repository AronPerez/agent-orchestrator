package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/pkg/messagefiles"
)

// The computer that starts the worker cannot look up a session of this one, so the start call names it.
func TestSpawnOnAnotherComputerNamesTheSessionThatWroteTheBrief(t *testing.T) {
	hostname, _ := os.Hostname()
	session := map[string]string{"AO_SESSION_ID": "repo-2", "AO_PROJECT_ID": "repo"}
	file := filepath.Join(t.TempDir(), "invoices.csv")
	if err := os.WriteFile(file, []byte("a,b"), 0o600); err != nil {
		t.Fatal(err)
	}
	terminalTab := map[string]string{"AO_SESSION_ID": "repo-2", "AO_PROJECT_ID": "repo", "AO_SHELL_TERMINAL": "1"}
	for _, tc := range []struct {
		name, route string
		env         map[string]string
		extra       []string
		wantName    string
		wantID      any
	}{
		{name: "saved in the app", route: "saved", env: session, wantName: "repo-2 on " + fitHostLabel(hostname)},
		{name: "by address", route: "url", env: session, wantName: "repo-2 on " + fitHostLabel(hostname)},
		// Earlier versions sent the id by address. A start that can be repeated still does:
		// it must stay the same request for a worker they started.
		{name: "by address, with a request id", route: "url", env: session, extra: []string{"--request-id", "r1"}, wantName: "repo-2 on " + fitHostLabel(hostname), wantID: "repo-2"},
		{name: "by address, with a file and its id", route: "url", env: session, extra: []string{"--attach", file, "--client-message-id", "m1"}, wantName: "repo-2 on " + fitHostLabel(hostname), wantID: "repo-2"},
		// The command makes up an id, and names it for the retry if the upload fails.
		{name: "by address, with a file", route: "url", env: session, extra: []string{"--attach", file}, wantName: "repo-2 on " + fitHostLabel(hostname), wantID: "repo-2"},
		{name: "saved in the app, with a request id", route: "saved", env: session, extra: []string{"--request-id", "r1"}, wantName: "repo-2 on " + fitHostLabel(hostname)},
		{name: "from the account", route: "account", env: session, wantName: "repo-2 on laptop"},
		{name: "saved in the app, a person in a session's terminal tab", route: "saved", env: terminalTab},
		{name: "from the account, a person in a session's terminal tab", route: "account", env: terminalTab},
		{name: "from the account, a person", route: "account"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var starts []map[string]any
			destination := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/identity":
					writeSavedHostIdentity(t, w, r)
				case "/api/v1/coordination/capabilities":
					_, _ = io.WriteString(w, `{"capabilities":["automation-authored","host-qualified-parent"]}`)
				case "/api/v1/projects/demo":
					_, _ = io.WriteString(w, `{"status":"ok","project":{"id":"demo","name":"Demo","kind":"single-repo"}}`)
				case "/api/v1/agents/readiness/ensure":
					_, _ = io.WriteString(w, authorizedAgentsJSON("codex"))
				case "/api/v1/sessions":
					var body map[string]any
					request := io.Reader(r.Body)
					if messagefiles.IsUpload(r) {
						bundle, err := messagefiles.Open(r)
						if err != nil {
							t.Error(err)
							return
						}
						request = bytes.NewReader(bundle.Request)
					}
					if err := json.NewDecoder(request).Decode(&body); err != nil {
						t.Error(err)
					}
					starts = append(starts, body)
					_, _ = io.WriteString(w, `{"session":{"id":"demo-9","status":"idle","displayName":"worker"}}`)
				default:
					http.NotFound(w, r)
				}
			})
			to := []string{"--host", testSavedHostLabel}
			if tc.route == "account" {
				setAccountSenderEnv(t, tc.env)
				signInToAccountMachine(t, false, false, destination)
				to = []string{"--host", "studio"}
			} else {
				clearCallerEnv(t)
				srv := configureSavedHost(t, destination)
				for key, value := range tc.env {
					t.Setenv(key, value)
				}
				if tc.route == "url" {
					t.Setenv("AO_TOKEN", testCoordination)
					to = []string{"--url", srv.URL}
				}
			}

			args := append(append(to, "--agent", "codex"), tc.extra...)
			_, stderr, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, spawnArgs("demo", args...)...)
			if err != nil || len(starts) != 1 {
				t.Fatalf("err = %v, starts = %v, stderr = %s", err, starts, stderr)
			}
			var wantName, wantHost any
			if tc.wantName != "" {
				wantName = tc.wantName
				wantHost = map[string]any{"hostId": testLocalHostID, "sessionId": "repo-2", "projectId": "repo"}
			}
			got := starts[0]
			if !reflect.DeepEqual(got["senderName"], wantName) || !reflect.DeepEqual(got["senderHost"], wantHost) {
				t.Errorf("sender = %v %v, want %v %v", got["senderName"], got["senderHost"], wantName, wantHost)
			}
			// The other computer may have a session of its own with this id.
			if got["senderSessionId"] != tc.wantID {
				t.Errorf("senderSessionId = %v, want %v", got["senderSessionId"], tc.wantID)
			}
		})
	}
}

func TestSpawnOnThisComputerNamesItsSessionByIDOnly(t *testing.T) {
	var starts []map[string]any
	retryServer(t, startedSession, &starts)
	clearCallerEnv(t)
	t.Setenv("AO_SESSION_ID", "repo-2")
	_, stderr, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, spawnArgs("demo")...)
	if err != nil || len(starts) != 1 {
		t.Fatalf("err = %v, starts = %v, stderr = %s", err, starts, stderr)
	}
	if got := starts[0]; got["senderSessionId"] != "repo-2" || got["senderName"] != nil || got["senderHost"] != nil {
		t.Fatalf("sender = %v %v %v, want the session id alone: the service here knows the session", got["senderSessionId"], got["senderName"], got["senderHost"])
	}
}
