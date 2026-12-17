package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
)

func TestOwnAgentTokenStaysOnThisComputer(t *testing.T) {
	for _, tc := range []struct {
		name string
		args func(*testing.T, string) []string
	}{
		{name: "url flag", args: func(_ *testing.T, rawURL string) []string {
			return []string{"session", "ls", "--url", rawURL}
		}},
		{name: "url environment", args: func(t *testing.T, rawURL string) []string {
			t.Setenv("AO_URL", rawURL)
			return []string{"session", "ls"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			aoHome(t)
			t.Setenv("AO_DATA_DIR", t.TempDir())
			t.Setenv(agentTokenEnv, issueAgentToken(t))
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]any{"sessions": []any{}})
			}))
			t.Cleanup(server.Close)

			var output bytes.Buffer
			err := executeWithDeps(Deps{Out: &output, Err: &output, HTTPClient: server.Client()}, tc.args(t, server.URL))
			if err == nil || !strings.Contains(err.Error(), "agent token of this computer") {
				t.Fatalf("err = %v, output = %q, want a local-token refusal", err, output.String())
			}
			if requests.Load() != 0 {
				t.Fatalf("remote requests = %d, want 0", requests.Load())
			}
		})
	}
}

func TestForeignAgentTokenIsSentToRemoteURL(t *testing.T) {
	aoHome(t)
	t.Setenv("AO_DATA_DIR", t.TempDir())
	_ = issueAgentToken(t)
	foreign := access.TokenPrefix + strings.Repeat("ab", 32)
	t.Setenv(agentTokenEnv, foreign)
	var authorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(map[string]any{"sessions": []any{}})
	}))
	t.Cleanup(server.Close)

	var output bytes.Buffer
	err := executeWithDeps(Deps{Out: &output, Err: &output, HTTPClient: server.Client()},
		[]string{"session", "ls", "--url", server.URL})
	if err != nil {
		t.Fatalf("session ls: %v, output = %q", err, output.String())
	}
	if authorization != "Bearer "+foreign {
		t.Fatalf("Authorization = %q, want the remote machine's token", authorization)
	}
}

func TestSavedHostRefusesAgentTokenBeforeRequest(t *testing.T) {
	home := aoHome(t)
	t.Setenv("AO_DATA_DIR", t.TempDir())
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"hostId": "h_desk", "apiVersion": 1})
	}))
	t.Cleanup(server.Close)
	writeRemotes(t, home, 0o600, remoteEntry{
		Label: "desk", URL: server.URL, HostID: "h_desk", CoordinationToken: "aoc_coordination",
	})
	t.Setenv(remotesFileEnv, filepath.Join(home, ".ao", remotesFileName))
	t.Setenv(agentTokenEnv, access.TokenPrefix+strings.Repeat("cd", 32))

	var output bytes.Buffer
	err := executeWithDeps(Deps{Out: &output, Err: &output, HTTPClient: server.Client()},
		[]string{"session", "ls", "--host", "desk"})
	if ExitCode(err) != exitRefused || !strings.Contains(err.Error(), "--host") || !strings.Contains(err.Error(), agentTokenEnv) {
		t.Fatalf("err = %v, exit = %d, output = %q, want an AO_TOKEN refusal", err, ExitCode(err), output.String())
	}
	if requests.Load() != 0 {
		t.Fatalf("remote requests = %d, want 0", requests.Load())
	}
}

func TestAgentTokenRefusesRemoteURLWhenConfigCannotLoad(t *testing.T) {
	aoHome(t)
	t.Setenv("AO_DATA_DIR", t.TempDir())
	t.Setenv("AO_PORT", "not-a-port")
	t.Setenv(agentTokenEnv, access.TokenPrefix+strings.Repeat("ef", 32))
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"sessions": []any{}})
	}))
	t.Cleanup(server.Close)

	var output bytes.Buffer
	err := executeWithDeps(Deps{Out: &output, Err: &output, HTTPClient: server.Client()},
		[]string{"session", "ls", "--url", server.URL})
	if err == nil || !strings.Contains(err.Error(), "cannot check "+agentTokenEnv) || !strings.Contains(err.Error(), "invalid AO_PORT") {
		t.Fatalf("err = %v, output = %q, want a fail-closed config error", err, output.String())
	}
	if requests.Load() != 0 {
		t.Fatalf("remote requests = %d, want 0", requests.Load())
	}
}

func TestAgentTokenRefusesRemoteURLWhenRegistryIsMalformed(t *testing.T) {
	aoHome(t)
	dataDir := t.TempDir()
	t.Setenv("AO_DATA_DIR", dataDir)
	path := access.TokensPath(dataDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(agentTokenEnv, access.TokenPrefix+strings.Repeat("12", 32))
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"sessions": []any{}})
	}))
	t.Cleanup(server.Close)

	var output bytes.Buffer
	err := executeWithDeps(Deps{Out: &output, Err: &output, HTTPClient: server.Client()},
		[]string{"session", "ls", "--url", server.URL})
	if err == nil || !strings.Contains(err.Error(), "cannot check "+agentTokenEnv) {
		t.Fatalf("err = %v, output = %q, want a fail-closed registry error", err, output.String())
	}
	if requests.Load() != 0 {
		t.Fatalf("remote requests = %d, want 0", requests.Load())
	}
}

func TestForeignAgentTokenWithoutRegistryIsSentToRemoteURL(t *testing.T) {
	aoHome(t)
	t.Setenv("AO_DATA_DIR", t.TempDir())
	foreign := access.TokenPrefix + strings.Repeat("34", 32)
	t.Setenv(agentTokenEnv, foreign)
	var authorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(map[string]any{"sessions": []any{}})
	}))
	t.Cleanup(server.Close)

	var output bytes.Buffer
	err := executeWithDeps(Deps{Out: &output, Err: &output, HTTPClient: server.Client()},
		[]string{"session", "ls", "--url", server.URL})
	if err != nil {
		t.Fatalf("session ls: %v, output = %q", err, output.String())
	}
	if authorization != "Bearer "+foreign {
		t.Fatalf("Authorization = %q, want the remote machine's token", authorization)
	}
}

func issueAgentToken(t *testing.T) string {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	registry, err := access.LoadRegistry(access.TokensPath(cfg.DataDir))
	if err != nil {
		t.Fatal(err)
	}
	grant, err := access.NewGrant("read", nil, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	_, secret, err := registry.Create("remote-test", grant, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return secret
}
