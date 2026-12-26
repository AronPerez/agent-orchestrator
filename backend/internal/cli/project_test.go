package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	projectsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/project"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestBuildProjectConfig_OrchestratorPrompt(t *testing.T) {
	cfg, err := buildProjectConfig(projectSetConfigOptions{}, func(name string) bool { return name == "orchestrator-prompt-file" }, func() (projectConfig, error) { return projectConfig{DefaultBranch: "develop"}, nil }, "## role\nhi")
	if err != nil {
		t.Fatalf("buildProjectConfig: %v", err)
	}
	if cfg.OrchestratorPrompt != "## role\nhi" || cfg.DefaultBranch != "develop" {
		t.Fatalf("OrchestratorPrompt = %q", cfg.OrchestratorPrompt)
	}
}

func TestBuildProjectConfig_PromptWithConfigJSONConflicts(t *testing.T) {
	if _, err := buildProjectConfig(projectSetConfigOptions{configJSON: `{"defaultBranch":"x"}`}, nil, nil, "p"); err == nil {
		t.Fatal("expected error combining prompt with --config-json")
	}
}

func TestReadOrchestratorPrompt(t *testing.T) {
	if got, err := readOrchestratorPrompt(strings.NewReader(""), ""); err != nil || got != "" {
		t.Fatalf("empty path: got %q err %v", got, err)
	}
	if got, err := readOrchestratorPrompt(strings.NewReader("from stdin"), "-"); err != nil || got != "from stdin" {
		t.Fatalf("stdin: got %q err %v", got, err)
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "prompt.md")
	if err := os.WriteFile(p, []byte("from file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := readOrchestratorPrompt(strings.NewReader(""), p); err != nil || got != "from file" {
		t.Fatalf("file: got %q err %v", got, err)
	}
	if _, err := readOrchestratorPrompt(strings.NewReader(""), filepath.Join(dir, "nope.md")); err == nil {
		t.Fatal("missing file should error")
	}
}

type projectCapture struct {
	method string
	path   string
	body   []byte
}

func projectServer(t *testing.T, status int, respBody string) (*httptest.Server, *projectCapture) {
	t.Helper()
	capture := &projectCapture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capture.method = r.Method
		capture.path = r.URL.Path
		data, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read request body: %v", err)
		}
		capture.body = data
		if !strings.HasPrefix(r.URL.Path, "/api/v1/projects") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, respBody)
	}))
	t.Cleanup(srv.Close)
	return srv, capture
}

func TestProjectSetConfig_TrackerIntakeFlags(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectServer(t, http.StatusOK, `{"project":{"id":"demo","path":"/repo/demo"}}`)
	writeRunFileFor(t, cfg, srv)

	_, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "set-config", "demo", "--tracker-intake", "--tracker-repo", "acme/demo", "--tracker-assignee", "alice", "--tracker-label", "self-merge-candidate")
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	if capture.method != http.MethodPut || capture.path != "/api/v1/projects/demo/config" {
		t.Fatalf("request = %s %s, want PUT /api/v1/projects/demo/config", capture.method, capture.path)
	}
	var got setConfigRequest
	if err := json.Unmarshal(capture.body, &got); err != nil {
		t.Fatalf("decode request: %v\nbody=%s", err, capture.body)
	}
	// Provider is omitted: the daemon infers it from the project's git origin.
	if !got.Config.TrackerIntake.Enabled || got.Config.TrackerIntake.Provider != "" || got.Config.TrackerIntake.Repo != "acme/demo" || got.Config.TrackerIntake.Assignee != "alice" || got.Config.TrackerIntake.Label != "self-merge-candidate" {
		t.Fatalf("tracker intake request = %#v", got.Config.TrackerIntake)
	}
}

func TestProjectSetConfig_ExplicitEnvCanReplacePlaceholder(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectConfigServer(t, `{"status":"ok","project":{"id":"demo","config":{"env":{"SYNTHETIC_VALUE":"[REDACTED]"}}}}`)
	writeRunFileFor(t, cfg, srv)
	_, _, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, "project", "set-config", "demo", "--env", "SYNTHETIC_VALUE=[REDACTED]")
	if err != nil {
		t.Fatal(err)
	}
	var request setConfigRequest
	if err := json.Unmarshal(capture.putBody, &request); err != nil || !slices.Equal(request.ReplaceEnv, []string{"SYNTHETIC_VALUE"}) {
		t.Fatal("explicit replacement was not marked")
	}
}

func TestProjectSetConfig_OrdinaryEnvWorksWithStrictOlderDaemon(t *testing.T) {
	cfg := setConfigEnv(t)
	var putBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/demo":
			_, _ = io.WriteString(w, `{"status":"ok","project":{"id":"demo","config":{"env":{"SYNTHETIC_VALUE":"[REDACTED]"}}}}`)
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/projects/demo/config":
			putBody, _ = io.ReadAll(r.Body)
			var request struct {
				Config       json.RawMessage `json:"config"`
				BaseRevision string          `json:"baseRevision,omitempty"`
			}
			decoder := json.NewDecoder(strings.NewReader(string(putBody)))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&request) != nil {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"error":{"code":"INVALID_JSON","message":"Invalid JSON body"}}`)
				return
			}
			_, _ = io.WriteString(w, `{"project":{"id":"demo"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	_, _, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, "project", "set-config", "demo", "--env", "SYNTHETIC_VALUE=maple-hill-426")
	if err != nil || strings.Contains(string(putBody), `"replaceEnv"`) {
		t.Fatal("ordinary replacement failed against a strict older daemon or sent replacement metadata")
	}
}

func TestProjectSetConfig_ConcurrencyFlags(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectConfigServer(t, `{"status":"ok","project":{"id":"demo","config":`+storedProjectConfig+`}}`)
	writeRunFileFor(t, cfg, srv)

	_, errOut, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }},
		"project", "set-config", "demo", "--concurrency-max", "4", "--concurrency-starts-per-tick", "1")
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	got := putConfig(t, capture)
	if got.Concurrency.MaxConcurrent != 4 || got.Concurrency.MaxStartsPerPass != 1 {
		t.Fatalf("concurrency = %+v", got.Concurrency)
	}
	if got.AgentConfig.Effort != "high" || got.WorkerContracts.StallMinutes != 17 {
		t.Fatalf("unrelated config was not preserved: %+v", got)
	}
}

func TestProjectSetConfig_TrackerIntakeJSON(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectServer(t, http.StatusOK, `{"project":{"id":"demo","path":"/repo/demo"}}`)
	writeRunFileFor(t, cfg, srv)

	_, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "set-config", "demo", "--config-json", `{"worker":{"agent":"amp","agentConfig":{"mode":"ultra"}},"trackerIntake":{"enabled":true,"provider":"github","assignee":"alice"}}`)
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	var got setConfigRequest
	if err := json.Unmarshal(capture.body, &got); err != nil {
		t.Fatalf("decode request: %v\nbody=%s", err, capture.body)
	}
	if !got.Config.TrackerIntake.Enabled || got.Config.TrackerIntake.Provider != "github" || got.Config.TrackerIntake.Assignee != "alice" {
		t.Fatalf("tracker intake request = %#v", got.Config.TrackerIntake)
	}
	if got.Config.Worker.Agent != "amp" || got.Config.Worker.AgentConfig.Mode != "ultra" {
		t.Fatalf("worker config = %#v, want preserved amp ultra mode", got.Config.Worker)
	}
}

func TestProjectSetConfig_PreRemoveFlags(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectServer(t, http.StatusOK, `{"project":{"id":"demo","path":"/repo/demo"}}`)
	writeRunFileFor(t, cfg, srv)

	_, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "set-config", "demo", "--pre-remove", "docker compose down -v", "--pre-remove", "rm -rf .cache")
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	if capture.method != http.MethodPut || capture.path != "/api/v1/projects/demo/config" {
		t.Fatalf("request = %s %s, want PUT /api/v1/projects/demo/config", capture.method, capture.path)
	}
	var got setConfigRequest
	if err := json.Unmarshal(capture.body, &got); err != nil {
		t.Fatalf("decode request: %v\nbody=%s", err, capture.body)
	}
	want := []string{"docker compose down -v", "rm -rf .cache"}
	if len(got.Config.PreRemove) != len(want) || got.Config.PreRemove[0] != want[0] || got.Config.PreRemove[1] != want[1] {
		t.Fatalf("preRemove request = %#v, want %q", got.Config.PreRemove, want)
	}
}

func TestProjectSetConfig_PreRemoveConfigJSON(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectServer(t, http.StatusOK, `{"project":{"id":"demo","path":"/repo/demo"}}`)
	writeRunFileFor(t, cfg, srv)

	_, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "set-config", "demo", "--config-json", `{"postCreate":["npm install"],"preRemove":["docker compose down -v"]}`)
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	var got setConfigRequest
	if err := json.Unmarshal(capture.body, &got); err != nil {
		t.Fatalf("decode request: %v\nbody=%s", err, capture.body)
	}
	// #7514: preRemove must survive --config-json instead of being dropped.
	if len(got.Config.PreRemove) != 1 || got.Config.PreRemove[0] != "docker compose down -v" {
		t.Fatalf("preRemove request = %#v, want preserved from --config-json", got.Config.PreRemove)
	}
	if len(got.Config.PostCreate) != 1 || got.Config.PostCreate[0] != "npm install" {
		t.Fatalf("postCreate request = %#v", got.Config.PostCreate)
	}
}

func TestProjectSetConfig_VerifyFlags(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectServer(t, http.StatusOK, `{"project":{"id":"demo","path":"/repo/demo"}}`)
	writeRunFileFor(t, cfg, srv)

	_, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "set-config", "demo", "--verify", "go test ./...", "--verify", "npm run typecheck")
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	if capture.method != http.MethodPut || capture.path != "/api/v1/projects/demo/config" {
		t.Fatalf("request = %s %s, want PUT /api/v1/projects/demo/config", capture.method, capture.path)
	}
	var got setConfigRequest
	if err := json.Unmarshal(capture.body, &got); err != nil {
		t.Fatalf("decode request: %v\nbody=%s", err, capture.body)
	}
	want := []string{"go test ./...", "npm run typecheck"}
	if !reflect.DeepEqual(got.Config.Verify, want) {
		t.Fatalf("verify request = %#v, want %q", got.Config.Verify, want)
	}
}

func TestBuildProjectConfigTrackerIntakeFlags(t *testing.T) {
	changed := func(name string) bool {
		return name == "tracker-intake" || name == "tracker-repo" || name == "tracker-assignee"
	}
	current := func() (projectConfig, error) { return projectConfig{}, nil }
	got, err := buildProjectConfig(projectSetConfigOptions{
		trackerIntake:   true,
		trackerRepo:     "acme/demo",
		trackerAssignee: "alice",
	}, changed, current, "")
	if err != nil {
		t.Fatal(err)
	}
	// Provider is omitted: the daemon infers it from the project's git origin.
	if !got.TrackerIntake.Enabled || got.TrackerIntake.Provider != "" || got.TrackerIntake.Repo != "acme/demo" || got.TrackerIntake.Assignee != "alice" {
		t.Fatalf("tracker intake config = %#v", got.TrackerIntake)
	}
}

func TestBuildProjectConfigPausedKeepsRoutines(t *testing.T) {
	changed := func(name string) bool { return name == "paused" }
	current := func() (projectConfig, error) {
		return projectConfig{Routines: []routineConfig{{ID: "rt_a", Name: "Brief", Schedule: "0 9 * * *", Instruction: "Summarize"}}}, nil
	}
	got, err := buildProjectConfig(projectSetConfigOptions{paused: "true"}, changed, current, "")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Paused || len(got.Routines) != 1 {
		t.Fatalf("config = %#v, want paused with its routine kept", got)
	}
	if got, err = buildProjectConfig(projectSetConfigOptions{paused: "false"}, changed, current, ""); err != nil || got.Paused {
		t.Fatalf("--paused false = %#v, %v", got.Paused, err)
	}
	if _, err := buildProjectConfig(projectSetConfigOptions{paused: "soon"}, changed, current, ""); err == nil {
		t.Fatal("--paused soon was accepted")
	}
}

func TestBuildProjectConfigDigestOnOff(t *testing.T) {
	changed := func(name string) bool { return name == "digest" }
	current := func() (projectConfig, error) { return projectConfig{}, nil }
	got, err := buildProjectConfig(projectSetConfigOptions{digest: "on"}, changed, current, "")
	if err != nil || got.Digest == nil || !got.Digest.Enabled {
		t.Fatalf("--digest on = %#v, %v", got.Digest, err)
	}
	if got, err = buildProjectConfig(projectSetConfigOptions{digest: "off"}, changed, current, ""); err != nil || got.Digest.Enabled {
		t.Fatalf("--digest off = %#v, %v", got.Digest, err)
	}
	if _, err := buildProjectConfig(projectSetConfigOptions{digest: "sometimes"}, changed, current, ""); err == nil {
		t.Fatal("--digest sometimes was accepted")
	}
}

// TestProjectConfigMirrorsDomainJSONKeys fails when the CLI's hand-written
// projectConfig drifts from domain.ProjectConfig. A key the CLI does not model
// is silently dropped by every set-config round trip.
func TestProjectConfigMirrorsDomainJSONKeys(t *testing.T) {
	want := map[string]bool{}
	jsonKeyPaths(reflect.TypeOf(domain.ProjectConfig{}), "", want)
	got := map[string]bool{}
	jsonKeyPaths(reflect.TypeOf(projectConfig{}), "", got)
	for key := range want {
		if !got[key] {
			t.Errorf("CLI projectConfig is missing domain key %q", key)
		}
	}
	for key := range got {
		if !want[key] {
			t.Errorf("CLI projectConfig has key %q that domain.ProjectConfig does not", key)
		}
	}
}

// jsonKeyPaths records every JSON key path typ encodes, descending through
// pointers, slices, and nested structs so keys like worker.agentConfig.effort
// are compared too. It does not support embedded structs, which encoding/json
// promotes inline, and it compares key names only, not types.
func jsonKeyPaths(typ reflect.Type, prefix string, out map[string]bool) {
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < typ.NumField(); i++ {
		field := typ.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if !field.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = field.Name
		}
		out[prefix+name] = true
		jsonKeyPaths(field.Type, prefix+name+".", out)
	}
}

// TestProjectConfigFlagsListsEveryFieldFlag fails when a set-config field flag
// is registered but missing from projectConfigFlags, which would make a call
// with only that flag a "provide at least one config flag" usage error.
func TestProjectConfigFlagsListsEveryFieldFlag(t *testing.T) {
	notFieldFlags := map[string]bool{"config-json": true, "clear": true, "json": true}
	cmd := newProjectSetConfigCommand(&commandContext{})
	cmd.LocalFlags().VisitAll(func(f *pflag.Flag) {
		if !notFieldFlags[f.Name] && !slices.Contains(projectConfigFlags, f.Name) {
			t.Errorf("set-config flag --%s is missing from projectConfigFlags", f.Name)
		}
	})
	for _, name := range projectConfigFlags {
		if cmd.LocalFlags().Lookup(name) == nil {
			t.Errorf("projectConfigFlags has %q, which set-config does not register", name)
		}
	}
}

// storedProjectConfig carries a mix of CLI-managed and desktop-only fields so
// partial updates prove they preserve every config field they do not change.
const storedProjectConfig = `{"sessionPrefix":"old","env":{"KEEP":"1"},"preRemove":["make clean"],"verify":["go test ./..."],` +
	`"agentConfig":{"model":"m1","effort":"high"},"worker":{"agent":"codex","agentConfig":{"effort":"medium"}},` +
	`"reviewers":[{"harness":"claude-code","agentConfig":{"effort":"max"}}],"workersRequestReview":true,"browserTemporary":true,"workersMayStartWorkers":true,` +
	`"workerContracts":{"stallMinutes":17},"autonomy":{"mode":"observe","reserved":["production","design"]}}`

type projectConfigCapture struct {
	requests []string
	putBody  []byte
	putReply string
}

// projectConfigServer serves getBody for GET /api/v1/projects/demo and records
// the API requests it sees plus the PUT /api/v1/projects/demo/config body.
func projectConfigServer(t *testing.T, getBody string) (*httptest.Server, *projectConfigCapture) {
	t.Helper()
	capture := &projectConfigCapture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/v1/") {
			capture.requests = append(capture.requests, r.Method+" "+r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/projects/demo":
			_, _ = io.WriteString(w, getBody)
		case r.Method == http.MethodPut && r.URL.Path == "/api/v1/projects/demo/config":
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read request body: %v", err)
			}
			capture.putBody = data
			_, _ = io.WriteString(w, cmp.Or(capture.putReply, `{"project":{"id":"demo"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, capture
}

// putConfig decodes the captured PUT body as the daemon does, into
// domain.ProjectConfig, so the assertion sees what the daemon would store.
func putConfig(t *testing.T, capture *projectConfigCapture) domain.ProjectConfig {
	t.Helper()
	var body struct {
		Config domain.ProjectConfig `json:"config"`
	}
	if err := json.Unmarshal(capture.putBody, &body); err != nil {
		t.Fatalf("decode PUT body: %v\nbody=%s", err, capture.putBody)
	}
	return body.Config
}

func decodeStoredProjectConfig(t *testing.T) domain.ProjectConfig {
	t.Helper()
	var cfg domain.ProjectConfig
	if err := json.Unmarshal([]byte(storedProjectConfig), &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestProjectSetConfig_FlagsUpdateOnlyChangedFields(t *testing.T) {
	tests := []struct {
		name   string
		args   []string
		change func(cfg *domain.ProjectConfig)
	}{
		{
			name: "changed flags overwrite only their fields",
			args: []string{"--session-prefix", "new", "--model", "m2"},
			change: func(cfg *domain.ProjectConfig) {
				cfg.SessionPrefix = "new"
				cfg.AgentConfig.Model = "m2"
			},
		},
		{
			name: "an empty flag value clears that field",
			args: []string{"--session-prefix="},
			change: func(cfg *domain.ProjectConfig) {
				cfg.SessionPrefix = ""
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := setConfigEnv(t)
			srv, capture := projectConfigServer(t, `{"status":"ok","project":{"id":"demo","config":`+storedProjectConfig+`}}`)
			writeRunFileFor(t, cfg, srv)

			args := append([]string{"project", "set-config", "demo"}, tt.args...)
			_, errOut, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, args...)
			if err != nil {
				t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
			}
			wantRequests := []string{"GET /api/v1/projects/demo", "PUT /api/v1/projects/demo/config"}
			if !reflect.DeepEqual(capture.requests, wantRequests) {
				t.Fatalf("requests = %q, want %q", capture.requests, wantRequests)
			}
			want := decodeStoredProjectConfig(t)
			tt.change(&want)
			if got := putConfig(t, capture); !reflect.DeepEqual(got, want) {
				t.Fatalf("PUT config = %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestProjectSetConfig_ConfigJSONKeepsEffortAndPreRemove(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectConfigServer(t, `{"status":"ok","project":{"id":"demo"}}`)
	writeRunFileFor(t, cfg, srv)

	_, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "set-config", "demo", "--config-json", storedProjectConfig)
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	// --config-json is a full replacement, so it never reads the current config.
	if want := []string{"PUT /api/v1/projects/demo/config"}; !reflect.DeepEqual(capture.requests, want) {
		t.Fatalf("requests = %q, want %q", capture.requests, want)
	}
	want := decodeStoredProjectConfig(t)
	if got := putConfig(t, capture); !reflect.DeepEqual(got, want) {
		t.Fatalf("PUT config = %+v\nwant %+v", got, want)
	}
}

func TestProjectSetConfig_NoConfigFlagIsUsageErrorWithoutRequests(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectConfigServer(t, `{"status":"ok","project":{"id":"demo"}}`)
	writeRunFileFor(t, cfg, srv)

	_, _, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "set-config", "demo", "--json")
	if got := ExitCode(err); got != 2 {
		t.Fatalf("exit code = %d (err %v), want 2", got, err)
	}
	if len(capture.requests) != 0 {
		t.Fatalf("requests = %q, want none before the usage check passes", capture.requests)
	}
}

func TestProjectSetConfig_FlagsRefuseDegradedProject(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectConfigServer(t, `{"status":"degraded","project":{"id":"demo","resolveError":"config missing"}}`)
	writeRunFileFor(t, cfg, srv)

	_, _, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "set-config", "demo", "--session-prefix", "new")
	if err == nil {
		t.Fatal("expected an error for a degraded project")
	}
	if want := []string{"GET /api/v1/projects/demo"}; !reflect.DeepEqual(capture.requests, want) {
		t.Fatalf("requests = %q, want only the GET; a degraded project has no config to merge into", capture.requests)
	}
}

func TestProjectList_Success(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectServer(t, http.StatusOK, `{"projects":[{"id":"zeta","name":"Zeta","sessionPrefix":"zeta"},{"id":"alpha","name":"Alpha","sessionPrefix":"alpha","resolveError":"config missing"}]}`)
	writeRunFileFor(t, cfg, srv)

	out, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "ls")
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	if capture.method != http.MethodGet || capture.path != "/api/v1/projects" {
		t.Fatalf("request = %s %s, want GET /api/v1/projects", capture.method, capture.path)
	}
	if !strings.Contains(out, "ID") || !strings.Contains(out, "SESSION PREFIX") {
		t.Fatalf("output missing table header:\n%s", out)
	}
	if strings.Index(out, "alpha") > strings.Index(out, "zeta") {
		t.Fatalf("projects should be sorted by id in output:\n%s", out)
	}
	if !strings.Contains(out, "degraded: config missing") {
		t.Fatalf("output missing degraded status:\n%s", out)
	}
}

func TestProjectList_JSON(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, _ := projectServer(t, http.StatusOK, `{"projects":[{"id":"demo","name":"Demo","sessionPrefix":"demo"}]}`)
	writeRunFileFor(t, cfg, srv)

	out, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "ls", "--json")
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	var got projectListResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode json output: %v\nout=%s", err, out)
	}
	if len(got.Projects) != 1 || got.Projects[0].ID != "demo" {
		t.Fatalf("projects = %#v, want demo", got.Projects)
	}
}

func TestProjectList_Empty(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, _ := projectServer(t, http.StatusOK, `{"projects":[]}`)
	writeRunFileFor(t, cfg, srv)

	out, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "ls")
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	if !strings.Contains(out, "No projects registered") || !strings.Contains(out, "ao project add --path") {
		t.Fatalf("empty output missing hint:\n%s", out)
	}
}

func TestProjectGet_Success(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectServer(t, http.StatusOK, `{"status":"ok","project":{"id":"demo","name":"Demo","path":"/repo/demo","repo":"git@example.com:demo.git","defaultBranch":"main","agent":"codex"}}`)
	writeRunFileFor(t, cfg, srv)

	out, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "get", "demo")
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	if capture.method != http.MethodGet || capture.path != "/api/v1/projects/demo" {
		t.Fatalf("request = %s %s, want GET /api/v1/projects/demo", capture.method, capture.path)
	}
	for _, want := range []string{"Project demo (ok)", "name: Demo", "path: /repo/demo", "default branch: main", "agent: codex"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
}

func TestProjectGet_EnvironmentIsWriteOnly(t *testing.T) {
	cfg := setConfigEnv(t)
	store, err := sqlitetest.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.UpsertProject(context.Background(), domain.ProjectRecord{
		ID: "demo", Path: t.TempDir(), DisplayName: "Demo", RegisteredAt: time.Now().UTC(), Kind: domain.ProjectKindScratch,
		Config: domain.ProjectConfig{Env: map[string]string{"SYNTHETIC_VALUE": "violet-orchard-7341"}},
	}); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := httptest.NewServer(httpd.NewRouterWithControl(config.Config{}, log, nil, httpd.APIDeps{Projects: projectsvc.New(store)}, httpd.ControlDeps{}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	for _, args := range [][]string{{"project", "get", "demo"}, {"project", "get", "demo", "--json"}} {
		out, _, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, args...)
		if err != nil || !strings.Contains(out, "SYNTHETIC_VALUE") || !strings.Contains(out, "[REDACTED]") || strings.Contains(out, "violet") || strings.Contains(out, "orchard") || strings.Contains(out, "7341") {
			t.Fatal("CLI output did not retain the name with a full placeholder")
		}
	}
}

func TestProjectGet_JSON(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectServer(t, http.StatusOK, `{"status":"degraded","project":{"id":"demo","name":"Demo","path":"/repo/demo","resolveError":"config missing","config":{"orchestratorRulesFile":"docs/orch.md","worker":{"agent":"amp","agentConfig":{"mode":"high"}}}}}`)
	writeRunFileFor(t, cfg, srv)

	out, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "get", "demo", "--json")
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	if capture.method != http.MethodGet || capture.path != "/api/v1/projects/demo" {
		t.Fatalf("request = %s %s, want GET /api/v1/projects/demo", capture.method, capture.path)
	}
	var got projectGetResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode json output: %v\nout=%s", err, out)
	}
	if got.Status != "degraded" || got.Project.ID != "demo" || got.Project.ResolveError != "config missing" {
		t.Fatalf("get json = %#v, want degraded demo with resolve error", got)
	}
	if got.Project.Config == nil || got.Project.Config.OrchestratorRulesFile != "docs/orch.md" {
		t.Fatalf("get json orchestratorRulesFile = %#v, want preserved", got.Project.Config)
	}
	if got.Project.Config == nil || got.Project.Config.Worker.AgentConfig.Mode != "high" {
		t.Fatalf("get json worker config = %#v, want preserved amp high mode", got.Project.Config)
	}
}

func TestProjectGet_MissingArg(t *testing.T) {
	setConfigEnv(t)
	_, _, err := executeCLI(t, Deps{}, "project", "get")
	if err == nil {
		t.Fatal("expected missing arg error")
	}
	if got := ExitCode(err); got != 2 {
		t.Fatalf("exit code = %d, want 2", got)
	}
}

func TestProjectGet_NotFound(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, _ := projectServer(t, http.StatusNotFound, `{"error":"not_found","code":"PROJECT_NOT_FOUND","message":"Unknown project"}`)
	writeRunFileFor(t, cfg, srv)

	_, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "get", "missing")
	if err == nil {
		t.Fatal("expected not found error")
	}
	if got := ExitCode(err); got != 1 {
		t.Fatalf("exit code = %d, want 1", got)
	}
	if !strings.Contains(err.Error(), "PROJECT_NOT_FOUND") && !strings.Contains(errOut, "PROJECT_NOT_FOUND") {
		t.Fatalf("error did not surface not found envelope: %v\nstderr=%s", err, errOut)
	}
}

func TestProjectSetConfig_RulesFlags(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectServer(t, http.StatusOK, `{"status":"ok","project":{"id":"demo","config":{"agentRules":"Old worker.","agentRulesFile":"old/rules.md","orchestratorRules":"Old orch.","orchestratorRulesFile":"old/orch.md","reviewerRules":"Old reviewer.","reviewerRulesFile":"old/review.md"}}}`)
	writeRunFileFor(t, cfg, srv)

	out, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "set-config", "demo",
		"--agent-rules", "Run tests.",
		"--agent-rules-file", "docs/rules.md",
		"--orchestrator-rules", "Delegate.",
		"--orchestrator-rules-file", "docs/orch.md",
		"--reviewer-rules", "Flag missing tests.",
		"--reviewer-rules-file", "docs/review.md",
	)
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	if capture.method != http.MethodPut || capture.path != "/api/v1/projects/demo/config" {
		t.Fatalf("request = %s %s, want PUT /api/v1/projects/demo/config", capture.method, capture.path)
	}
	var got setConfigRequest
	if err := json.Unmarshal(capture.body, &got); err != nil {
		t.Fatalf("decode request body: %v\nbody=%s", err, capture.body)
	}
	if got.Config.AgentRules != "Run tests." || got.Config.AgentRulesFile != "docs/rules.md" || got.Config.OrchestratorRules != "Delegate." || got.Config.OrchestratorRulesFile != "docs/orch.md" ||
		got.Config.ReviewerRules != "Flag missing tests." || got.Config.ReviewerRulesFile != "docs/review.md" {
		t.Fatalf("rules config = %#v", got.Config)
	}
	if !strings.Contains(out, "updated config for project demo") {
		t.Fatalf("output missing update message:\n%s", out)
	}
}

func TestProjectSetConfig_ConfigJSONKeepsOrchestratorRulesFile(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectServer(t, http.StatusOK, `{"status":"ok","project":{"id":"demo"}}`)
	writeRunFileFor(t, cfg, srv)

	_, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "set-config", "demo", "--config-json", `{"orchestratorRulesFile":"docs/orch.md"}`)
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	var got setConfigRequest
	if err := json.Unmarshal(capture.body, &got); err != nil {
		t.Fatalf("decode request body: %v\nbody=%s", err, capture.body)
	}
	if got.Config.OrchestratorRulesFile != "docs/orch.md" {
		t.Fatalf("config-json dropped orchestratorRulesFile: %s", capture.body)
	}
}

func TestProjectSetConfig_ReviewerJSON(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectServer(t, http.StatusOK, `{"status":"ok","project":{"id":"demo","config":{"sessionPrefix":"work","reviewers":[{"harness":"claude-code"}]}}}`)
	writeRunFileFor(t, cfg, srv)

	_, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "set-config", "demo", "--config-json", `{"reviewers":[{"harness":"claude-code"}],"sessionPrefix":"work"}`)
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	var got setConfigRequest
	if err := json.Unmarshal(capture.body, &got); err != nil {
		t.Fatalf("decode request body: %v\nbody=%s", err, capture.body)
	}
	if len(got.Config.Reviewers) != 1 || got.Config.Reviewers[0].Harness != "claude-code" {
		t.Fatalf("reviewers config = %#v, want claude-code reviewer preserved", got.Config.Reviewers)
	}
}

func TestProjectSetConfig_ReviewerFlags(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectServer(t, http.StatusOK, `{"status":"ok","project":{"id":"demo"}}`)
	writeRunFileFor(t, cfg, srv)

	_, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "set-config", "demo", "--reviewer", "claude-code")
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	var got setConfigRequest
	if err := json.Unmarshal(capture.body, &got); err != nil {
		t.Fatalf("decode request body: %v\nbody=%s", err, capture.body)
	}
	if len(got.Config.Reviewers) != 1 || got.Config.Reviewers[0].Harness != "claude-code" {
		t.Fatalf("reviewers config = %#v, want single claude-code reviewer", got.Config.Reviewers)
	}
}

func TestProjectRemove_RequiresID(t *testing.T) {
	setConfigEnv(t)
	_, _, err := executeCLI(t, Deps{}, "project", "rm")
	if err == nil {
		t.Fatal("expected missing id error")
	}
	if got := ExitCode(err); got != 2 {
		t.Fatalf("exit code = %d, want 2", got)
	}
}

func TestProjectRemove_NotFound(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, _ := projectServer(t, http.StatusNotFound, `{"error":"not_found","code":"PROJECT_NOT_FOUND","message":"Unknown project"}`)
	writeRunFileFor(t, cfg, srv)

	_, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "rm", "missing", "--yes")
	if err == nil {
		t.Fatal("expected not found error")
	}
	if got := ExitCode(err); got != 1 {
		t.Fatalf("exit code = %d, want 1", got)
	}
	if !strings.Contains(err.Error(), "PROJECT_NOT_FOUND") && !strings.Contains(errOut, "PROJECT_NOT_FOUND") {
		t.Fatalf("error did not surface not found envelope: %v\nstderr=%s", err, errOut)
	}
}

func TestProjectRemove_AbortsWhenConfirmationDoesNotMatch(t *testing.T) {
	setConfigEnv(t)
	out, _, err := executeCLI(t, Deps{
		In: strings.NewReader("nope\n"),
	}, "project", "rm", "demo")
	if err != nil {
		t.Fatalf("unexpected abort error: %v", err)
	}
	if !strings.Contains(out, "Type the project id to confirm") || !strings.Contains(out, "aborted") {
		t.Fatalf("output missing prompt/abort:\n%s", out)
	}
}

func TestProjectRemove_DeletesAfterConfirmation(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectServer(t, http.StatusOK, `{"ok":true,"id":"demo"}`)
	writeRunFileFor(t, cfg, srv)

	out, errOut, err := executeCLI(t, Deps{
		In:           strings.NewReader("demo\n"),
		ProcessAlive: func(int) bool { return true },
	}, "project", "rm", "demo")
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	if capture.method != http.MethodDelete || capture.path != "/api/v1/projects/demo" {
		t.Fatalf("request = %s %s, want DELETE /api/v1/projects/demo", capture.method, capture.path)
	}
	if !strings.Contains(out, "removed project demo") {
		t.Fatalf("output missing removal message:\n%s", out)
	}
}

func TestProjectRemove_JSONDocumentedEnvelope(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectServer(t, http.StatusOK, `{"ok":true,"id":"demo"}`)
	writeRunFileFor(t, cfg, srv)

	out, errOut, err := executeCLI(t, Deps{
		In:           strings.NewReader("wrong\n"),
		ProcessAlive: func(int) bool { return true },
	}, "project", "rm", "demo", "--yes", "--json")
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	if capture.method != http.MethodDelete || capture.path != "/api/v1/projects/demo" {
		t.Fatalf("request = %s %s, want DELETE /api/v1/projects/demo", capture.method, capture.path)
	}
	var got projectRemoveResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode json output: %v\nout=%s", err, out)
	}
	if !got.OK || got.ID != "demo" || got.ProjectID != "" {
		t.Fatalf("remove json = %#v, want documented ok/id envelope", got)
	}
}

func TestProjectRemove_JSONBackendEnvelope(t *testing.T) {
	cfg := setConfigEnv(t)
	removedStorageDir := false
	srv, _ := projectServer(t, http.StatusOK, `{"projectId":"demo","removedStorageDir":false}`)
	writeRunFileFor(t, cfg, srv)

	out, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "rm", "demo", "--yes", "--json")
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	var got projectRemoveResult
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode json output: %v\nout=%s", err, out)
	}
	if got.ProjectID != "demo" || got.RemovedStorageDir == nil || *got.RemovedStorageDir != removedStorageDir {
		t.Fatalf("remove json = %#v, want backend projectId/removedStorageDir envelope", got)
	}
}

func TestProjectRemove_EmptySuccessFallsBackToRequestedID(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, _ := projectServer(t, http.StatusNoContent, ``)
	writeRunFileFor(t, cfg, srv)

	out, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "rm", "demo", "--yes")
	if err != nil {
		t.Fatalf("unexpected error for empty 2xx body: %v\nstderr=%s", err, errOut)
	}
	if !strings.Contains(out, "removed project demo") {
		t.Fatalf("output missing fallback removal id:\n%s", out)
	}
}

func TestProjectRemove_YesSkipsConfirmationAndSupportsBackendRemoveEnvelope(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectServer(t, http.StatusOK, `{"projectId":"demo","removedStorageDir":false}`)
	writeRunFileFor(t, cfg, srv)

	out, errOut, err := executeCLI(t, Deps{
		In:           strings.NewReader("wrong\n"),
		ProcessAlive: func(int) bool { return true },
	}, "project", "rm", "demo", "--yes")
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	if capture.method != http.MethodDelete || capture.path != "/api/v1/projects/demo" {
		t.Fatalf("request = %s %s, want DELETE /api/v1/projects/demo", capture.method, capture.path)
	}
	if strings.Contains(out, "Type the project id") || !strings.Contains(out, "removed project demo") {
		t.Fatalf("--yes output should skip prompt and print removal:\n%s", out)
	}
}

// The daemon has always returned `path` in the projects list; the CLI's own
// summary struct dropped it on decode, so neither the table nor --json could
// answer "where does this project actually live" — which is the whole question
// when the answering daemon is on another machine.
func TestProjectList_SurfacesPath(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, _ := projectServer(t, http.StatusOK,
		`{"projects":[{"id":"zeta","name":"Zeta","sessionPrefix":"zeta","path":"/srv/repos/zeta"}]}`)
	writeRunFileFor(t, cfg, srv)

	out, errOut, err := executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, "project", "ls")
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	if !strings.Contains(out, "PATH") {
		t.Fatalf("table missing PATH column:\n%s", out)
	}
	if !strings.Contains(out, "/srv/repos/zeta") {
		t.Fatalf("table missing the project path:\n%s", out)
	}

	// --json must carry it too: a remote-aware UI reads that, not the table.
	out, errOut, err = executeCLI(t, Deps{ProcessAlive: func(int) bool { return true }}, "project", "ls", "--json")
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	if !strings.Contains(out, `"path": "/srv/repos/zeta"`) && !strings.Contains(out, `"path":"/srv/repos/zeta"`) {
		t.Fatalf("--json dropped the path:\n%s", out)
	}
}

// --- item 8: destructive verbs must name the daemon they act on -------------
//
// `project rm` is correct about WHICH daemon it removes from; the defect is
// that neither the prompt nor the success line said so. A project id is not
// host-qualified — the same id can exist on two daemons — so echoing it back
// carries no information about the machine that is about to lose it.
//
// Local output must stay byte-identical, so the local case asserts an exact
// literal. Path-free by design so it asserts identically on every runner OS.
func TestProjectRemoveNamesTheDaemon(t *testing.T) {
	removeServer := func(t *testing.T) (*httptest.Server, *[]string) {
		t.Helper()
		var requests []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requests = append(requests, r.Method+" "+r.URL.Path)
			if r.Method == http.MethodGet && r.URL.Path == "/api/v1/identity" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"hostId":"h_remote","apiVersion":1}`)
				return
			}
			if r.Method != http.MethodDelete || r.URL.Path != "/api/v1/projects/demo" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ok":true,"projectId":"demo"}`)
		}))
		t.Cleanup(srv.Close)
		return srv, &requests
	}

	t.Run("remote names the daemon in the prompt and the success line", func(t *testing.T) {
		srv, _ := removeServer(t)
		aoHome(t)
		setConfigEnv(t)
		t.Setenv("AO_TOKEN", "tok")

		out, _, err := executeCLI(t, Deps{
			In:           strings.NewReader("demo\n"),
			ProcessAlive: func(int) bool { t.Error("ProcessAlive consulted for a remote target"); return false },
		}, "project", "rm", "demo", "--url", srv.URL)
		if err != nil {
			t.Fatalf("project rm --url: %v", err)
		}
		want := `Remove project "demo" on the remote daemon at ` + srv.URL +
			"? Type the project id to confirm: " +
			"removed project demo on the remote daemon at " + srv.URL + "\n"
		if out != want {
			t.Fatalf("remote rm output = %q, want %q", out, want)
		}
	})

	t.Run("local output is byte-identical", func(t *testing.T) {
		cfg := setConfigEnv(t)
		srv, _ := removeServer(t)
		writeRunFileFor(t, cfg, srv)

		out, _, err := executeCLI(t, Deps{
			In:           strings.NewReader("demo\n"),
			ProcessAlive: func(int) bool { return true },
		}, "project", "rm", "demo")
		if err != nil {
			t.Fatalf("project rm: %v", err)
		}
		want := "Remove project \"demo\"? Type the project id to confirm: removed project demo\n"
		if out != want {
			t.Fatalf("local rm output = %q, want %q (local output must not change)", out, want)
		}
	})

	// The prompt must still gate: a mistyped id aborts, and the DELETE is never
	// sent. It would be an ugly irony to break a destructive-action confirmation
	// while making it clearer.
	t.Run("a mismatched id still aborts and sends nothing", func(t *testing.T) {
		srv, requests := removeServer(t)
		aoHome(t)
		setConfigEnv(t)
		t.Setenv("AO_TOKEN", "tok")

		out, _, err := executeCLI(t, Deps{In: strings.NewReader("nope\n")},
			"project", "rm", "demo", "--url", srv.URL)
		if err != nil {
			t.Fatalf("project rm --url with a mismatched id: %v", err)
		}
		if !strings.HasSuffix(out, "aborted\n") {
			t.Fatalf("output = %q, want it to end with \"aborted\"", out)
		}
		for _, req := range *requests {
			if strings.HasPrefix(req, http.MethodDelete+" ") {
				t.Errorf("request %q reached the daemon after a declined confirmation", req)
			}
		}
	})
}

// The CLI mirrors the daemon's config DTO by hand, so a field missing from the
// mirror is dropped silently — the caller sees "updated config" for a setting
// that never left the process.
func TestProjectSetConfig_SessionInterfaceJSONReachesTheDaemon(t *testing.T) {
	cfg := setConfigEnv(t)
	srv, capture := projectServer(t, http.StatusOK, `{"project":{"id":"demo","path":"/repo/demo"}}`)
	writeRunFileFor(t, cfg, srv)

	_, errOut, err := executeCLI(t, Deps{
		ProcessAlive: func(int) bool { return true },
	}, "project", "set-config", "demo", "--config-json", `{"sessionInterface":"chat"}`)
	if err != nil {
		t.Fatalf("unexpected error: %v\nstderr=%s", err, errOut)
	}
	var got setConfigRequest
	if err := json.Unmarshal(capture.body, &got); err != nil {
		t.Fatalf("decode request: %v\nbody=%s", err, capture.body)
	}
	if got.Config.SessionInterface != "chat" {
		t.Fatalf("sessionInterface = %q, want %q", got.Config.SessionInterface, "chat")
	}
}
