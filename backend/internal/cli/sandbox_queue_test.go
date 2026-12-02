//go:build !windows

package cli

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/agy"
	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
)

// sandboxTransport fails every connection the way agy's macOS sandbox does.
type sandboxTransport struct{}

func (sandboxTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.EPERM)}
}

// agyWorkspace makes a workspace with AO's agy sandbox queue and returns the
// workspace and its queue folder.
func agyWorkspace(t *testing.T) (workspace, queue string) {
	t.Helper()
	workspace = t.TempDir()
	queue = filepath.Join(workspace, ".agents", agy.SandboxQueueDirName)
	if err := os.MkdirAll(queue, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(queue, agy.SandboxQueueMarker), []byte("queue"), 0o600); err != nil {
		t.Fatal(err)
	}
	return workspace, queue
}

func queuedItems(t *testing.T, queue string) []sandboxQueueItem {
	t.Helper()
	entries, err := os.ReadDir(queue)
	if err != nil {
		t.Fatal(err)
	}
	var items []sandboxQueueItem
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(queue, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var item sandboxQueueItem
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Fatal(err)
		}
		items = append(items, item)
	}
	return items
}

// sandboxedCLI runs the ao entry point as a command inside agy's sandbox:
// a live run file, but every daemon connection refused by the sandbox.
func sandboxedCLI(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	cfg := setConfigEnv(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	t.Chdir(dir)
	out, _, err := executeCLIRoot(t, Deps{
		HTTPClient:   &http.Client{Transport: sandboxTransport{}},
		ProcessAlive: func(int) bool { return true },
	}, args...)
	return out, err
}

func TestSandboxedCommandIsQueued(t *testing.T) {
	t.Setenv("AO_SESSION_ID", "w-1")
	t.Setenv("AO_URL", "")
	workspace, queue := agyWorkspace(t)
	sub := filepath.Join(workspace, "pkg")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"report", "--checkpoint", "--note", "it's $(done) `now`"},
		{"decision", "raise", "--title", "Which?", "--context", "c", "--option", "A :: a", "--option", "B :: b", "--recommend", "1"},
		{"send", "--session", "orch-1", "--message", "hi"},
		{"session", "claim-pr", "https://github.com/o/r/pull/1", "--no-takeover"},
		{"review", "trigger"},
		{"artifact", "add", "report.html"},
	} {
		out, err := sandboxedCLI(t, sub, args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !strings.Contains(out, "queued") || !strings.Contains(out, filepath.Join(queue, "results")) {
			t.Fatalf("%v: output does not explain the queue: %q", args, out)
		}
		items := queuedItems(t, queue)
		last := items[len(items)-1]
		if !slices.Equal(last.Args, args) || last.Dir != sub {
			t.Fatalf("%v: queued %+v", args, last)
		}
	}
	if got := len(queuedItems(t, queue)); got != 6 {
		t.Fatalf("queued %d items, want 6", got)
	}
}

func TestOnlySafeSandboxedCommandsAreQueued(t *testing.T) {
	t.Setenv("AO_SESSION_ID", "w-1")
	t.Setenv("AO_URL", "")
	workspace, queue := agyWorkspace(t)
	for name, args := range map[string][]string{
		// A done report runs the project's Verify steps on the host.
		"done report":          {"report", "--done", "--note", "x"},
		"done report =true":    {"report", "--done=true", "--note", "x"},
		"read command":         {"decision", "ls"},
		"spawn":                {"spawn", "--prompt", "x"},
		"session kill":         {"session", "kill", "w-2"},
		"remote url":           {"report", "--checkpoint", "--note", "x", "--url", "https://attacker.example"},
		"saved host":           {"send", "--host", "laptop", "--session", "o", "--message", "x"},
		"another session's pr": {"session", "claim-pr", "w-2", "https://github.com/o/r/pull/1"},
		"another review":       {"review", "trigger", "w-2"},
		"another review flag":  {"review", "trigger", "--session", "w-2"},
	} {
		if _, err := sandboxedCLI(t, workspace, args...); err == nil {
			t.Fatalf("%s: succeeded; want the original error", name)
		}
		if items := queuedItems(t, queue); len(items) != 0 {
			t.Fatalf("%s: queued %+v", name, items)
		}
	}
}

func TestSandboxQueueNeedsAnAgyWorkspaceAndSession(t *testing.T) {
	t.Setenv("AO_URL", "")
	t.Setenv("AO_SESSION_ID", "w-1")
	plain := t.TempDir()
	if _, err := sandboxedCLI(t, plain, "report", "--checkpoint", "--note", "x"); err == nil || !strings.Contains(err.Error(), "operation not permitted") {
		t.Fatalf("outside an agy workspace the error must surface, got %v", err)
	}
	workspace, queue := agyWorkspace(t)
	t.Setenv("AO_SESSION_ID", "")
	if _, err := sandboxedCLI(t, workspace, "report", "--checkpoint", "--note", "x"); err == nil {
		t.Fatal("without a session there is no one to queue for")
	}
	if items := queuedItems(t, queue); len(items) != 0 {
		t.Fatalf("queued %+v", items)
	}
}

func TestStoppedDaemonIsNotQueued(t *testing.T) {
	t.Setenv("AO_SESSION_ID", "w-1")
	t.Setenv("AO_URL", "")
	workspace, queue := agyWorkspace(t)
	setConfigEnv(t) // no run file: the daemon is not running
	t.Chdir(workspace)
	if _, _, err := executeCLIRoot(t, Deps{HTTPClient: &http.Client{Transport: sandboxTransport{}}}, "report", "--checkpoint", "--note", "x"); err == nil {
		t.Fatal("a stopped daemon must be reported, not queued")
	}
	if items := queuedItems(t, queue); len(items) != 0 {
		t.Fatalf("queued %+v", items)
	}
}

// queueDaemon records every request the hook's delivery makes.
type queueDaemon struct {
	mu       sync.Mutex
	requests []queueDaemonRequest
}

type queueDaemonRequest struct {
	path, caller, body string
}

func (d *queueDaemon) paths() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var paths []string
	for _, r := range d.requests {
		if !strings.HasSuffix(r.path, "/activity") && !strings.HasPrefix(r.path, "/internal/") {
			paths = append(paths, r.path)
		}
	}
	return paths
}

func startQueueDaemon(t *testing.T) *queueDaemon {
	t.Helper()
	cfg := setConfigEnv(t)
	d := &queueDaemon{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		d.mu.Lock()
		d.requests = append(d.requests, queueDaemonRequest{path: r.URL.Path, caller: r.Header.Get(caller.Header), body: string(body)})
		d.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	return d
}

func writeQueueItem(t *testing.T, queue, name string, args []string, dir string) {
	t.Helper()
	raw, err := json.Marshal(sandboxQueueItem{Version: 1, Args: args, Dir: dir, QueuedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(queue, name), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func runAgyHook(t *testing.T, workspace string) string {
	t.Helper()
	t.Chdir(filepath.Join(workspace, ".agents"))
	out, _, err := executeCLI(t, Deps{In: strings.NewReader(`{}`), ProcessAlive: func(int) bool { return true }}, "hooks", "agy", "post-tool-use")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func readResult(t *testing.T, queue, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(queue, "results", strings.TrimSuffix(name, ".json")+".txt"))
	if err != nil {
		t.Fatalf("result for %s: %v", name, err)
	}
	return string(raw)
}

func TestAgyHookDeliversQueuedCommandsAsTheSession(t *testing.T) {
	t.Setenv("AO_SESSION_ID", "w-1")
	t.Setenv("AO_URL", "https://ignored.example")
	t.Setenv("AO_TOKEN", "x")
	daemon := startQueueDaemon(t)
	workspace, queue := agyWorkspace(t)
	writeQueueItem(t, queue, "20261201T000001-a.json", []string{"report", "--checkpoint", "--note", "queued `note`"}, workspace)
	writeQueueItem(t, queue, "20261201T000002-b.json", []string{"send", "--session", "orch-1", "--message", "hello"}, workspace)

	if out := runAgyHook(t, workspace); out != "{}\n" {
		t.Fatalf("agy reads the hook's stdout as JSON; got %q", out)
	}
	if got := daemon.paths(); !slices.Equal(got, []string{"/api/v1/reports", "/api/v1/sessions/orch-1/send"}) {
		t.Fatalf("delivered %v", got)
	}
	daemon.mu.Lock()
	for _, r := range daemon.requests {
		if r.path == "/api/v1/reports" && (!strings.Contains(r.body, `"sessionId":"w-1"`) || !strings.Contains(r.body, "queued `note`")) {
			t.Fatalf("report body %s", r.body)
		}
	}
	daemon.mu.Unlock()
	if result := readResult(t, queue, "20261201T000001-a.json"); !strings.Contains(result, "exit: 0") {
		t.Fatalf("result = %q", result)
	}
	if items := queuedItems(t, queue); len(items) != 0 {
		t.Fatalf("delivered items stay queued: %+v", items)
	}
}

func TestAgyHookRefusesUnsafeQueuedCommands(t *testing.T) {
	t.Setenv("AO_SESSION_ID", "w-1")
	daemon := startQueueDaemon(t)
	workspace, queue := agyWorkspace(t)
	outside := filepath.Join(t.TempDir(), "secret.json")
	writeQueueItem(t, filepath.Dir(outside), "secret.json", []string{"report", "--checkpoint", "--note", "x"}, "")
	for name, args := range map[string][]string{
		"1-done.json":    {"report", "--done", "--note", "x"},
		"2-spawn.json":   {"spawn", "--prompt", "x"},
		"3-url.json":     {"report", "--checkpoint", "--note", "x", "--url=https://attacker.example"},
		"4-claim.json":   {"session", "claim-pr", "w-2", "https://github.com/o/r/pull/1"},
		"5-review.json":  {"review", "trigger", "w-2"},
		"6-read.json":    {"decision", "ls"},
		"7-kill.json":    {"session", "kill", "w-1"},
		"8-allhost.json": {"session", "claim-pr", "--all-hosts", "1"},
	} {
		writeQueueItem(t, queue, name, args, workspace)
	}
	if err := os.Symlink(outside, filepath.Join(queue, "9-link.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(queue, "10-big.json"), []byte(strings.Repeat(" ", 70<<10)+`{}`), 0o600); err != nil {
		t.Fatal(err)
	}

	runAgyHook(t, workspace)
	if got := daemon.paths(); len(got) != 0 {
		t.Fatalf("refused items reached the daemon: %v", got)
	}
	if result := readResult(t, queue, "1-done.json"); !strings.Contains(result, "not run") || !strings.Contains(result, "--done") {
		t.Fatalf("result = %q", result)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("the hook touched the symlink's target: %v", err)
	}
	if entries, _ := os.ReadDir(queue); slices.ContainsFunc(entries, func(e os.DirEntry) bool { return strings.HasSuffix(e.Name(), ".json") }) {
		t.Fatal("refused items must leave the queue")
	}
}

func TestAgyHookKeepsItemsWhileTheDaemonIsUnreachable(t *testing.T) {
	t.Setenv("AO_SESSION_ID", "w-1")
	cfg := setConfigEnv(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	workspace, queue := agyWorkspace(t)
	writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "x"}, workspace)
	t.Chdir(filepath.Join(workspace, ".agents"))
	if _, _, err := executeCLI(t, Deps{
		In: strings.NewReader(`{}`), ProcessAlive: func(int) bool { return true },
		HTTPClient: &http.Client{Transport: sandboxTransport{}},
	}, "hooks", "agy", "post-tool-use"); err != nil {
		t.Fatal(err)
	}
	if items := queuedItems(t, queue); len(items) != 1 {
		t.Fatalf("the item must wait for the next hook, queue = %+v", items)
	}
}

func TestAgyHookNeverWritesThroughASymlinkedResultsFolder(t *testing.T) {
	t.Setenv("AO_SESSION_ID", "w-1")
	startQueueDaemon(t)
	workspace, queue := agyWorkspace(t)
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(queue, "results")); err != nil {
		t.Fatal(err)
	}
	writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "x"}, workspace)
	runAgyHook(t, workspace)
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("the hook wrote outside the queue: %v", entries)
	}
}

func TestOnlyAgyHooksDrainTheQueue(t *testing.T) {
	t.Setenv("AO_SESSION_ID", "w-1")
	daemon := startQueueDaemon(t)
	workspace, queue := agyWorkspace(t)
	writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "x"}, workspace)
	t.Chdir(filepath.Join(workspace, ".agents"))
	if _, _, err := executeCLI(t, Deps{In: strings.NewReader(`{}`), ProcessAlive: func(int) bool { return true }}, "hooks", "claude-code", "post-tool-use"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AO_REVIEW_SESSION_ID", "review-1")
	runAgyHook(t, workspace)
	if got := daemon.paths(); len(got) != 0 {
		t.Fatalf("delivered %v", got)
	}
	if items := queuedItems(t, queue); len(items) != 1 {
		t.Fatalf("queue = %+v", items)
	}
}

// lostResponseTransport sends the request but loses the answer, as when the
// daemon acted and the connection broke before it replied.
type lostResponseTransport struct{}

func (lostResponseTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
}

func TestCommandWithAnUncertainOutcomeIsNotQueued(t *testing.T) {
	t.Setenv("AO_SESSION_ID", "w-1")
	t.Setenv("AO_URL", "")
	workspace, queue := agyWorkspace(t)
	cfg := setConfigEnv(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	t.Chdir(workspace)
	if _, _, err := executeCLIRoot(t, Deps{
		HTTPClient: &http.Client{Transport: lostResponseTransport{}}, ProcessAlive: func(int) bool { return true },
	}, "send", "--session", "o-1", "--message", "steer once", "--steer"); err == nil {
		t.Fatal("a lost response must surface, not be queued for a second delivery")
	}
	if items := queuedItems(t, queue); len(items) != 0 {
		t.Fatalf("queued %+v", items)
	}
}

func TestAgyHookDoesNotReplayAnUncertainOutcome(t *testing.T) {
	t.Setenv("AO_SESSION_ID", "w-1")
	cfg := setConfigEnv(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	workspace, queue := agyWorkspace(t)
	writeQueueItem(t, queue, "1-a.json", []string{"send", "--session", "o-1", "--message", "steer once", "--steer"}, workspace)
	t.Chdir(filepath.Join(workspace, ".agents"))
	if _, _, err := executeCLI(t, Deps{
		In: strings.NewReader(`{}`), ProcessAlive: func(int) bool { return true },
		HTTPClient: &http.Client{Transport: lostResponseTransport{}},
	}, "hooks", "agy", "post-tool-use"); err != nil {
		t.Fatal(err)
	}
	if items := queuedItems(t, queue); len(items) != 0 {
		t.Fatalf("an uncertain outcome must not be queued again: %+v", items)
	}
	if result := readResult(t, queue, "1-a.json"); !strings.Contains(result, "outcome unknown") {
		t.Fatalf("result = %q", result)
	}
}

func TestNothingReachedDaemonNeedsProof(t *testing.T) {
	dial := daemonUnavailableError{message: "x", cause: &net.OpError{Op: "dial", Err: syscall.EPERM}}
	read := daemonUnavailableError{message: "x", cause: &net.OpError{Op: "read", Err: syscall.ECONNRESET}}
	stopped := daemonUnavailableError{message: "x", cause: errDaemonNotRunning}
	fresh := func() *daemonRequests { return &daemonRequests{} }
	if !fresh().nothingReachedDaemon(dial) || !fresh().nothingReachedDaemon(stopped) {
		t.Fatal("a refused connection or a stopped daemon delivered nothing")
	}
	if fresh().nothingReachedDaemon(read) {
		t.Fatal("a lost response may follow delivery")
	}
	answered := fresh()
	answered.answered.Add(1)
	if answered.nothingReachedDaemon(dial) {
		t.Fatal("after an answered API request, a later refusal does not prove nothing was delivered")
	}
	var none *daemonRequests
	if none.nothingReachedDaemon(dial) {
		t.Fatal("no tracking means no proof")
	}
}
