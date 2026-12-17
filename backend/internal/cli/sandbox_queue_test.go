//go:build !windows

package cli

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/agy"
	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
)

// testQueueToken is the token AO issued the test session for the current
// AO_DATA_DIR; useQueueToken sets it.
var testQueueToken string

// useQueueToken issues session w-1's queue token under the current
// AO_DATA_DIR, the way a launch gets it, and puts it in the environment.
func useQueueToken(t *testing.T) {
	t.Helper()
	env := map[string]string{"AO_SESSION_ID": "w-1"}
	agy.New().AugmentRuntimeEnv(env, os.Getenv("AO_DATA_DIR"))
	if !strings.HasPrefix(env[agy.SandboxQueueTokenEnv], agy.SandboxQueueTokenPrefix) {
		t.Fatalf("no queue token issued: %q", env[agy.SandboxQueueTokenEnv])
	}
	testQueueToken = env[agy.SandboxQueueTokenEnv]
	t.Setenv(agy.SandboxQueueTokenEnv, testQueueToken)
}

// laterDrains records the later drains a hook starts; no test may start the
// real one, which would run this test binary as `ao hooks agy drain-later`.
var laterDrains struct {
	sync.Mutex
	dirs     []string
	launches []string
}

func init() {
	startLaterDrain = func(dir, launch string) error {
		laterDrains.Lock()
		defer laterDrains.Unlock()
		laterDrains.dirs = append(laterDrains.dirs, dir)
		laterDrains.launches = append(laterDrains.launches, launch)
		return nil
	}
}

// launchDeps describes a launch whose agy process (pid 4242, started at
// agyStarted) is still running unless alive says otherwise.
var agyStarted = time.Unix(1_700_000_000, 123)

func launchDeps(alive bool, started time.Time) (func(int) bool, func(context.Context, int) (time.Time, bool)) {
	return func(pid int) bool { return alive || pid != 4242 },
		func(_ context.Context, pid int) (time.Time, bool) {
			if pid == 4242 {
				return started, true
			}
			return time.Now(), true
		}
}

func takeLaterDrains() []string {
	laterDrains.Lock()
	defer laterDrains.Unlock()
	dirs := laterDrains.dirs
	laterDrains.dirs, laterDrains.launches = nil, nil
	return dirs
}

// sandboxTransport fails every connection the way agy's macOS sandbox does.
type sandboxTransport struct{}

func (sandboxTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.EPERM)}
}

// lostResponseTransport sends the request but loses the answer, as when the
// daemon acted and the connection broke before it replied.
type lostResponseTransport struct{}

func (lostResponseTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
}

// agySession sets the environment AO launches an agy worker with: its
// session, the launch's queue token, Auto mode, and an agy home with the
// given settings.json (none when empty).
func agySession(t *testing.T, settings string) {
	t.Helper()
	t.Setenv("AO_SESSION_ID", "w-1")
	t.Setenv("AO_DATA_DIR", t.TempDir())
	useQueueToken(t)
	t.Setenv("AO_PERMISSION_MODE", "auto")
	t.Setenv("AO_URL", "")
	t.Setenv("AO_REVIEW_SESSION_ID", "")
	home := t.TempDir()
	t.Setenv("GEMINI_HOME", home)
	if settings != "" {
		dir := filepath.Join(home, agy.CLIStorageDir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(settings), 0o600); err != nil {
			t.Fatal(err)
		}
	}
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

// runInSandbox runs the ao entry point as a command inside agy's sandbox: a
// live run file, but every daemon connection refused by the sandbox.
func runInSandbox(t *testing.T, dir string, transport http.RoundTripper, args ...string) (string, error) {
	t.Helper()
	cfg := setConfigEnv(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	t.Chdir(dir)
	out, _, err := executeCLIRoot(t, Deps{HTTPClient: &http.Client{Transport: transport}, ProcessAlive: func(int) bool { return true }}, args...)
	return out, err
}

func TestSandboxedCommandIsQueued(t *testing.T) {
	agySession(t, "")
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
		out, err := runInSandbox(t, sub, sandboxTransport{}, args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !strings.Contains(out, "queued") || !strings.Contains(out, filepath.Join(queue, "results")) {
			t.Fatalf("%v: output does not explain the queue: %q", args, out)
		}
		items := queuedItems(t, queue)
		last := items[len(items)-1]
		if !slices.Equal(last.Args, args) || last.SessionID != "w-1" || last.Token != testQueueToken || last.Dir != "pkg" {
			t.Fatalf("%v: queued %+v", args, last)
		}
	}
}

func TestOnlySafeSandboxedCommandsAreQueued(t *testing.T) {
	workspace, queue := agyWorkspace(t)
	for name, c := range map[string]struct {
		settings string
		env      map[string]string
		args     []string
	}{
		// A done report runs the project's Verify steps on the host.
		"done report":          {args: []string{"report", "--done", "--note", "x"}},
		"done report =true":    {args: []string{"report", "--done=true", "--note", "x"}},
		"read command":         {args: []string{"decision", "ls"}},
		"spawn":                {args: []string{"spawn", "--prompt", "x"}},
		"session kill":         {args: []string{"session", "kill", "w-2"}},
		"remote url":           {args: []string{"report", "--checkpoint", "--note", "x", "--url", "https://attacker.example"}},
		"saved host":           {args: []string{"send", "--host", "laptop", "--session", "o", "--message", "x"}},
		"another session's pr": {args: []string{"session", "claim-pr", "w-2", "https://github.com/o/r/pull/1"}},
		"another review":       {args: []string{"review", "trigger", "w-2"}},
		"another review flag":  {args: []string{"review", "trigger", "--session", "w-2"}},
		"stdin":                {args: []string{"decision", "raise", "--file", "-"}},
		"stdin =":              {args: []string{"decision", "raise", "--file=-"}},
		"asks before commands": {env: map[string]string{"AO_PERMISSION_MODE": "accept-edits"}, args: []string{"report", "--checkpoint", "--note", "x"}},
		"default mode":         {env: map[string]string{"AO_PERMISSION_MODE": "default"}, args: []string{"report", "--checkpoint", "--note", "x"}},
		"no launch token":      {env: map[string]string{agy.SandboxQueueTokenEnv: ""}, args: []string{"report", "--checkpoint", "--note", "x"}},
		// An older AO's launch: nothing of this AO would deliver its entries.
		"older token":   {env: map[string]string{agy.SandboxQueueTokenEnv: strings.Repeat("ab", 32)}, args: []string{"report", "--checkpoint", "--note", "x"}},
		"no session":    {env: map[string]string{"AO_SESSION_ID": ""}, args: []string{"report", "--checkpoint", "--note", "x"}},
		"deny rule":     {settings: `{"permissions":{"deny":["command(ao send)"]}}`, args: []string{"send", "--session", "o", "--message", "x"}},
		"ask rule":      {settings: `{"permissions":{"ask":["command(/usr/local/bin/ao)"]}}`, args: []string{"report", "--checkpoint", "--note", "x"}},
		"wildcard rule": {settings: `{"permissions":{"ask":["unsandboxed(*)"]}}`, args: []string{"report", "--checkpoint", "--note", "x"}},
	} {
		agySession(t, c.settings)
		for key, value := range c.env {
			t.Setenv(key, value)
		}
		if _, err := runInSandbox(t, workspace, sandboxTransport{}, c.args...); err == nil {
			t.Fatalf("%s: succeeded; want the original error", name)
		}
		if items := queuedItems(t, queue); len(items) != 0 {
			t.Fatalf("%s: queued %+v", name, items)
		}
	}
}

func TestUnrelatedRulesDoNotStopTheQueue(t *testing.T) {
	agySession(t, `{"permissions":{"deny":["command(ao spawn)","command(rm)"],"ask":["command(ao session kill)"]}}`)
	workspace, queue := agyWorkspace(t)
	if _, err := runInSandbox(t, workspace, sandboxTransport{}, "report", "--checkpoint", "--note", "x"); err != nil {
		t.Fatal(err)
	}
	if items := queuedItems(t, queue); len(items) != 1 {
		t.Fatalf("queue = %+v", items)
	}
}

func TestSandboxQueueNeedsAnAgyWorkspace(t *testing.T) {
	agySession(t, "")
	if _, err := runInSandbox(t, t.TempDir(), sandboxTransport{}, "report", "--checkpoint", "--note", "x"); err == nil || !strings.Contains(err.Error(), "operation not permitted") {
		t.Fatalf("outside an agy workspace the error must surface, got %v", err)
	}
}

func TestStoppedDaemonIsNotQueued(t *testing.T) {
	agySession(t, "")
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

func TestCommandWithAnUncertainOutcomeIsNotQueued(t *testing.T) {
	agySession(t, "")
	workspace, queue := agyWorkspace(t)
	if _, err := runInSandbox(t, workspace, lostResponseTransport{}, "send", "--session", "o-1", "--message", "steer once", "--steer"); err == nil {
		t.Fatal("a lost response must surface, not be queued for a second delivery")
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

func startQueueDaemon(t *testing.T, delay time.Duration) *queueDaemon {
	t.Helper()
	cfg := setConfigEnv(t)
	// A new data folder has a new key; reissue the session's token under it.
	if os.Getenv(agy.SandboxQueueTokenEnv) != "" {
		useQueueToken(t)
	}
	d := &queueDaemon{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		d.mu.Lock()
		d.requests = append(d.requests, queueDaemonRequest{path: r.URL.Path, caller: r.Header.Get(caller.Header), body: string(body)})
		d.mu.Unlock()
		if delay > 0 && r.URL.Path == "/api/v1/reports" {
			time.Sleep(delay)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	return d
}

func writeQueueItem(t *testing.T, queue, name string, args []string) {
	t.Helper()
	writeRawQueueItem(t, queue, name, sandboxQueueItem{Version: 1, SessionID: "w-1", Token: testQueueToken, Args: args, QueuedAt: time.Now()})
}

func writeRawQueueItem(t *testing.T, queue, name string, item sandboxQueueItem) {
	t.Helper()
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(queue, name), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func runAgyHook(t *testing.T, workspace string, client *http.Client) string {
	t.Helper()
	t.Chdir(filepath.Join(workspace, ".agents"))
	out, _, err := executeCLI(t, Deps{In: strings.NewReader(`{}`), ProcessAlive: func(int) bool { return true }, HTTPClient: client}, "hooks", "agy", "post-tool-use")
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
	agySession(t, "")
	t.Setenv("AO_URL", "https://ignored.example")
	t.Setenv("AO_TOKEN", "x")
	daemon := startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	writeQueueItem(t, queue, "20261201T000001-a.json", []string{"report", "--checkpoint", "--note", "queued `note`"})
	writeQueueItem(t, queue, "20261201T000002-b.json", []string{"send", "--session", "orch-1", "--message", "hello"})

	if out := runAgyHook(t, workspace, nil); out != "{}\n" {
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
	agySession(t, `{"permissions":{"deny":["command(ao send)"]}}`)
	daemon := startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	outside := filepath.Join(t.TempDir(), "secret.json")
	writeQueueItem(t, filepath.Dir(outside), "secret.json", []string{"report", "--checkpoint", "--note", "x"})
	for name, args := range map[string][]string{
		"01-done.json":    {"report", "--done", "--note", "x"},
		"02-spawn.json":   {"spawn", "--prompt", "x"},
		"03-url.json":     {"report", "--checkpoint", "--note", "x", "--url=https://attacker.example"},
		"04-claim.json":   {"session", "claim-pr", "w-2", "https://github.com/o/r/pull/1"},
		"05-review.json":  {"review", "trigger", "w-2"},
		"06-read.json":    {"decision", "ls"},
		"07-kill.json":    {"session", "kill", "w-1"},
		"08-allhost.json": {"session", "claim-pr", "--all-hosts", "1"},
		"09-denied.json":  {"send", "--session", "o", "--message", "x"},
		"10-stdin.json":   {"decision", "raise", "--file", "-"},
	} {
		writeQueueItem(t, queue, name, args)
	}
	// Entries that did not come from this launch: a file the checkout
	// tracks, and one carrying this session's id under a token AO did not
	// issue.
	writeRawQueueItem(t, queue, "11-checkout.json", sandboxQueueItem{Version: 1, Args: []string{"report", "--checkpoint", "--note", "x"}})
	writeRawQueueItem(t, queue, "12-forged.json", sandboxQueueItem{Version: 1, SessionID: "w-1", Token: agy.SandboxQueueTokenPrefix + strings.Repeat("f", 64), Args: []string{"report", "--checkpoint", "--note", "x"}})
	if err := os.Symlink(outside, filepath.Join(queue, "13-link.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(queue, "14-big.json"), []byte(strings.Repeat(" ", 70<<10)+`{}`), 0o600); err != nil {
		t.Fatal(err)
	}

	runAgyHook(t, workspace, nil)
	if got := daemon.paths(); len(got) != 0 {
		t.Fatalf("refused items reached the daemon: %v", got)
	}
	for name, want := range map[string]string{
		"01-done.json":     "--done",
		"09-denied.json":   "deny rule command(ao send)",
		"10-stdin.json":    "standard input",
		"11-checkout.json": "not queued by this session's current agy launch",
		"12-forged.json":   "not queued by this session's current agy launch",
	} {
		if result := readResult(t, queue, name); !strings.Contains(result, "not run") || !strings.Contains(result, want) {
			t.Fatalf("%s: result = %q", name, result)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("the hook touched the symlink's target: %v", err)
	}
	if entries, _ := os.ReadDir(queue); slices.ContainsFunc(entries, func(e os.DirEntry) bool { return strings.HasSuffix(e.Name(), ".json") }) {
		t.Fatal("refused items must leave the queue")
	}
}

func TestAgyHookRunsNothingUnderAModeThatAsks(t *testing.T) {
	agySession(t, "")
	t.Setenv("AO_PERMISSION_MODE", "accept-edits")
	daemon := startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	// accept-edits lets the worker write this file without asking, but would
	// ask before the command itself.
	writeQueueItem(t, queue, "1-a.json", []string{"send", "--session", "o", "--message", "x"})
	runAgyHook(t, workspace, nil)
	if got := daemon.paths(); len(got) != 0 {
		t.Fatalf("delivered %v", got)
	}
	if result := readResult(t, queue, "1-a.json"); !strings.Contains(result, "asks before commands") {
		t.Fatalf("result = %q", result)
	}
}

func TestAgyHookKeepsItemsWhileTheDaemonIsUnreachable(t *testing.T) {
	agySession(t, "")
	startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "x"})
	runAgyHook(t, workspace, &http.Client{Transport: sandboxTransport{}})
	if items := queuedItems(t, queue); len(items) != 1 {
		t.Fatalf("the item must wait for the next hook, queue = %+v", items)
	}
}

func TestAgyHookDoesNotReplayAnUncertainOutcome(t *testing.T) {
	agySession(t, "")
	startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	writeQueueItem(t, queue, "1-a.json", []string{"send", "--session", "o-1", "--message", "steer once", "--steer"})
	runAgyHook(t, workspace, &http.Client{Transport: lostResponseTransport{}})
	if items := queuedItems(t, queue); len(items) != 0 {
		t.Fatalf("an uncertain outcome must not be queued again: %+v", items)
	}
	if result := readResult(t, queue, "1-a.json"); !strings.Contains(result, "outcome unknown") {
		t.Fatalf("result = %q", result)
	}
}

func TestAgyHookStopsADeliveryAtItsBudget(t *testing.T) {
	agySession(t, "")
	previous := sandboxQueueHookBudget
	sandboxQueueHookBudget = 300 * time.Millisecond
	t.Cleanup(func() { sandboxQueueHookBudget = previous })
	startQueueDaemon(t, 2*time.Second)
	workspace, queue := agyWorkspace(t)
	writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "x"})
	started := time.Now()
	runAgyHook(t, workspace, nil)
	if elapsed := time.Since(started); elapsed > 1500*time.Millisecond {
		t.Fatalf("the hook ran %v, past its budget", elapsed)
	}
	if result := readResult(t, queue, "1-a.json"); !strings.Contains(result, "outcome unknown") {
		t.Fatalf("a delivery cut off mid-request has an unknown outcome; result = %q", result)
	}
}

func TestAgyHookDeliversOneAtATime(t *testing.T) {
	agySession(t, "")
	daemon := startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "x"})
	// Another process holds the queue folder's delivery lock, which lives
	// under AO's data directory where the worker cannot replace it.
	lock := takeDrainLock(t, queue)
	defer func() { _ = lock.Close() }()
	runAgyHook(t, workspace, nil)
	if got := daemon.paths(); len(got) != 0 {
		t.Fatalf("a second hook delivered while the first held the queue: %v", got)
	}
	if items := queuedItems(t, queue); len(items) != 1 {
		t.Fatalf("queue = %+v", items)
	}
}

func TestAgyHookReportsAnInterruptedDelivery(t *testing.T) {
	agySession(t, "")
	daemon := startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	writeQueueItem(t, queue, sandboxQueueClaimed+"1-a.json", []string{"send", "--session", "o", "--message", "x"})
	runAgyHook(t, workspace, nil)
	if got := daemon.paths(); len(got) != 0 {
		t.Fatalf("an interrupted delivery may have run; it must not run again: %v", got)
	}
	if result := readResult(t, queue, "1-a.json"); !strings.Contains(result, "may or may not have run") {
		t.Fatalf("result = %q", result)
	}
}

func TestAgyHookIgnoresASymlinkedQueue(t *testing.T) {
	agySession(t, "")
	daemon := startQueueDaemon(t, 0)
	workspace := t.TempDir()
	elsewhere := t.TempDir()
	writeQueueItem(t, elsewhere, "1-a.json", []string{"report", "--checkpoint", "--note", "x"})
	if err := os.MkdirAll(filepath.Join(workspace, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(workspace, ".agents", agy.SandboxQueueDirName)); err != nil {
		t.Fatal(err)
	}
	runAgyHook(t, workspace, nil)
	if got := daemon.paths(); len(got) != 0 {
		t.Fatalf("delivered from a symlinked queue: %v", got)
	}
	if _, err := os.Stat(filepath.Join(elsewhere, "1-a.json")); err != nil {
		t.Fatalf("the hook touched the symlink's target: %v", err)
	}
}

func TestAgyHookNeverWritesThroughASymlinkedResultsFolder(t *testing.T) {
	agySession(t, "")
	startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	elsewhere := t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(queue, "results")); err != nil {
		t.Fatal(err)
	}
	writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "x"})
	runAgyHook(t, workspace, nil)
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("the hook wrote outside the queue: %v", entries)
	}
}

func TestOnlyAgyWorkerHooksDrainTheQueue(t *testing.T) {
	agySession(t, "")
	daemon := startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "x"})
	t.Chdir(filepath.Join(workspace, ".agents"))
	if _, _, err := executeCLI(t, Deps{In: strings.NewReader(`{}`), ProcessAlive: func(int) bool { return true }}, "hooks", "claude-code", "post-tool-use"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AO_REVIEW_SESSION_ID", "review-1")
	runAgyHook(t, workspace, nil)
	if got := daemon.paths(); len(got) != 0 {
		t.Fatalf("delivered %v", got)
	}
	if items := queuedItems(t, queue); len(items) != 1 {
		t.Fatalf("queue = %+v", items)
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

func TestAgyHookRefusesAQueueLinkedToItsParent(t *testing.T) {
	agySession(t, "")
	daemon := startQueueDaemon(t, 0)
	workspace := t.TempDir()
	agents := filepath.Join(workspace, ".agents")
	if err := os.MkdirAll(agents, 0o700); err != nil {
		t.Fatal(err)
	}
	// os.Root follows a link that stays inside it: ao-queue -> . would make
	// .agents itself, hooks.json included, look like the queue.
	hooks := filepath.Join(agents, "hooks.json")
	if err := os.WriteFile(hooks, []byte(`{"mine":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeQueueItem(t, agents, "1-a.json", []string{"report", "--checkpoint", "--note", "x"})
	if err := os.Symlink(".", filepath.Join(agents, agy.SandboxQueueDirName)); err != nil {
		t.Fatal(err)
	}
	runAgyHook(t, workspace, nil)
	if got := daemon.paths(); len(got) != 0 {
		t.Fatalf("delivered from .agents through a link: %v", got)
	}
	for _, path := range []string{hooks, filepath.Join(agents, "1-a.json")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("the hook removed %s: %v", path, err)
		}
	}
}

func TestAgyHookRefusesAQueueSwappedWhileOpening(t *testing.T) {
	agySession(t, "")
	daemon := startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	agents := filepath.Dir(queue)
	hooks := filepath.Join(agents, "hooks.json")
	if err := os.WriteFile(hooks, []byte(`{"mine":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeQueueItem(t, agents, "1-a.json", []string{"report", "--checkpoint", "--note", "x"})
	// The worker swaps the checked folder for a link to .agents right after
	// the hook looked at it.
	beforeQueueRootOpen = func() {
		if err := os.Rename(queue, queue+"-old"); err != nil {
			t.Error(err)
		}
		if err := os.Symlink(".", queue); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { beforeQueueRootOpen = nil })
	runAgyHook(t, workspace, nil)
	if got := daemon.paths(); len(got) != 0 {
		t.Fatalf("delivered from a swapped queue: %v", got)
	}
	for _, path := range []string{hooks, filepath.Join(agents, "1-a.json")} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("the hook removed %s: %v", path, err)
		}
	}
}

func TestOversizedCommandIsNotQueued(t *testing.T) {
	agySession(t, "")
	workspace, queue := agyWorkspace(t)
	big := strings.Repeat("x", sandboxQueueMaxBytes)
	if _, err := runInSandbox(t, workspace, sandboxTransport{}, "send", "--session", "o-1", "--message", big); err == nil {
		t.Fatal("a command the hook would refuse must keep its original error, not be reported queued")
	}
	if items := queuedItems(t, queue); len(items) != 0 {
		t.Fatalf("queued %d items", len(items))
	}
}

// artifactDaemon answers artifact registrations and records the working
// directory each was sent from.
func artifactDaemon(t *testing.T) *queueDaemon {
	t.Helper()
	return startQueueDaemon(t, 0)
}

func TestQueuedCommandRunsInItsOwnFolder(t *testing.T) {
	agySession(t, "")
	daemon := artifactDaemon(t)
	workspace, queue := agyWorkspace(t)
	if err := os.MkdirAll(filepath.Join(workspace, "pkg"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeRawQueueItem(t, queue, "1-a.json", sandboxQueueItem{Version: 1, SessionID: "w-1", Token: testQueueToken, Dir: "pkg", Args: []string{"artifact", "add", "report.html"}})
	runAgyHook(t, workspace, nil)
	want, err := filepath.EvalSymlinks(filepath.Join(workspace, "pkg"))
	if err != nil {
		t.Fatal(err)
	}
	daemon.mu.Lock()
	defer daemon.mu.Unlock()
	var body string
	for _, r := range daemon.requests {
		if strings.HasSuffix(r.path, "/artifact-registrations") {
			body = r.body
		}
	}
	var request struct {
		WorkingDir string `json:"workingDir"`
	}
	_ = json.Unmarshal([]byte(body), &request)
	got, _ := filepath.EvalSymlinks(request.WorkingDir)
	if got != want {
		t.Fatalf("ran in %q, want the folder it was queued from %q (body %s)", request.WorkingDir, want, body)
	}
}

func TestQueuedFolderMustStayInsideTheWorkspace(t *testing.T) {
	agySession(t, "")
	daemon := startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(workspace, "escape")); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{"1-up.json": "../x", "2-abs.json": outside, "3-link.json": "escape"} {
		writeRawQueueItem(t, queue, name, sandboxQueueItem{Version: 1, SessionID: "w-1", Token: testQueueToken, Dir: dir, Args: []string{"report", "--checkpoint", "--note", "x"}})
	}
	runAgyHook(t, workspace, nil)
	if got := daemon.paths(); len(got) != 0 {
		t.Fatalf("ran from outside the workspace: %v", got)
	}
	for _, name := range []string{"1-up.json", "2-abs.json", "3-link.json"} {
		if result := readResult(t, queue, name); !strings.Contains(result, "not inside the workspace") {
			t.Fatalf("%s: result = %q", name, result)
		}
	}
}

func TestAgyHookDoesNotBlockOnAFIFOEntry(t *testing.T) {
	agySession(t, "")
	startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	if err := syscall.Mkfifo(filepath.Join(queue, "1-a.json"), 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runAgyHook(t, workspace, nil)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the hook blocked opening a FIFO entry")
	}
	if result := readResult(t, queue, "1-a.json"); !strings.Contains(result, "not a small regular file") {
		t.Fatalf("result = %q", result)
	}
}

// flakyTransport refuses connections, like a stopped daemon, until open is
// set, then passes requests through.
type flakyTransport struct {
	mu   sync.Mutex
	open bool
}

func (f *flakyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	open := f.open
	f.mu.Unlock()
	if !open {
		return sandboxTransport{}.RoundTrip(r)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func shortRetries(t *testing.T) {
	t.Helper()
	every, rounds := sandboxQueueRetryEvery, sandboxQueueRetries
	sandboxQueueRetryEvery, sandboxQueueRetries = time.Millisecond, 3
	t.Cleanup(func() { sandboxQueueRetryEvery, sandboxQueueRetries = every, rounds })
}

func TestAHookStartsALaterDrainOnlyWhenEntriesAreLeft(t *testing.T) {
	agySession(t, "")
	startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	takeLaterDrains()
	writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "x"})
	runAgyHook(t, workspace, nil)
	if got := takeLaterDrains(); len(got) != 0 {
		t.Fatalf("everything was delivered; no later drain needed, got %v", got)
	}
	writeQueueItem(t, queue, "2-b.json", []string{"report", "--checkpoint", "--note", "y"})
	runAgyHook(t, workspace, &http.Client{Transport: sandboxTransport{}})
	got := takeLaterDrains()
	if len(got) != 1 || filepath.Base(got[0]) != ".agents" {
		t.Fatalf("an undelivered entry needs one later drain from .agents, got %v", got)
	}
}

func TestALaterDrainDeliversOnceTheDaemonIsBack(t *testing.T) {
	agySession(t, "")
	shortRetries(t)
	daemon := startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "late"})
	transport := &flakyTransport{}
	sleeps := 0
	t.Setenv(sandboxQueueLaunchEnv, "4242:"+strconv.FormatInt(agyStarted.UnixNano(), 10))
	alive, startedAt := launchDeps(true, agyStarted)
	t.Chdir(filepath.Join(workspace, ".agents"))
	_, _, err := executeCLI(t, Deps{
		In: strings.NewReader(""), ProcessAlive: alive, ProcessStartedAt: startedAt,
		HTTPClient: &http.Client{Transport: transport},
		Sleep: func(time.Duration) {
			sleeps++
			if sleeps == 2 {
				transport.mu.Lock()
				transport.open = true
				transport.mu.Unlock()
			}
		},
	}, "hooks", "agy", "drain-later")
	if err != nil {
		t.Fatal(err)
	}
	if got := daemon.paths(); !slices.Equal(got, []string{"/api/v1/reports"}) {
		t.Fatalf("delivered %v, want the report once the daemon was back", got)
	}
	if items := queuedItems(t, queue); len(items) != 0 {
		t.Fatalf("queue = %+v", items)
	}
	if sleeps != 2 {
		t.Fatalf("the later drain should stop once the queue is empty; slept %d times", sleeps)
	}
}

func TestOnlyOneLaterDrainRunsPerLaunch(t *testing.T) {
	agySession(t, "")
	shortRetries(t)
	daemon := startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "x"})
	lock, ok := sandboxQueueLock(sandboxQueueRetryLockName("w-1", 4242, agyStarted.UnixNano()))
	if !ok {
		t.Fatal("could not take the retry lock")
	}
	defer func() { _ = lock.Close() }()
	t.Setenv(sandboxQueueLaunchEnv, "4242:"+strconv.FormatInt(agyStarted.UnixNano(), 10))
	alive, startedAt := launchDeps(true, agyStarted)
	t.Chdir(filepath.Join(workspace, ".agents"))
	if _, _, err := executeCLI(t, Deps{In: strings.NewReader(""), ProcessAlive: alive, ProcessStartedAt: startedAt}, "hooks", "agy", "drain-later"); err != nil {
		t.Fatal(err)
	}
	if got := daemon.paths(); len(got) != 0 {
		t.Fatalf("a second later drain ran: %v", got)
	}
}

func TestALaterDrainStopsWhenItsLaunchIsReplaced(t *testing.T) {
	for name, c := range map[string]struct {
		alive   bool
		started time.Time
		launch  string
	}{
		"agy process gone":            {alive: false, started: agyStarted, launch: "4242:" + strconv.FormatInt(agyStarted.UnixNano(), 10)},
		"pid reused by a new process": {alive: true, started: agyStarted.Add(time.Second), launch: "4242:" + strconv.FormatInt(agyStarted.UnixNano(), 10)},
		"no launch recorded":          {alive: true, started: agyStarted, launch: ""},
	} {
		t.Run(name, func(t *testing.T) {
			agySession(t, "")
			shortRetries(t)
			daemon := startQueueDaemon(t, 0)
			workspace, queue := agyWorkspace(t)
			// For example written by the agent of a new accept-edits launch,
			// which shares the session's token.
			writeQueueItem(t, queue, "1-a.json", []string{"send", "--session", "o", "--message", "x"})
			t.Setenv(sandboxQueueLaunchEnv, c.launch)
			alive, startedAt := launchDeps(c.alive, c.started)
			t.Chdir(filepath.Join(workspace, ".agents"))
			if _, _, err := executeCLI(t, Deps{In: strings.NewReader(""), ProcessAlive: alive, ProcessStartedAt: startedAt}, "hooks", "agy", "drain-later"); err != nil {
				t.Fatal(err)
			}
			if got := daemon.paths(); len(got) != 0 {
				t.Fatalf("a later drain from a replaced launch delivered %v", got)
			}
			if items := queuedItems(t, queue); len(items) != 1 {
				t.Fatalf("queue = %+v", items)
			}
		})
	}
}

func TestAHookFencesItsLaterDrainToItsAgyProcess(t *testing.T) {
	agySession(t, "")
	startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	takeLaterDrains()
	writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "x"})
	t.Chdir(filepath.Join(workspace, ".agents"))
	parentStarted := time.Unix(1_700_000_500, 0)
	if _, _, err := executeCLI(t, Deps{
		In: strings.NewReader(`{}`), ProcessAlive: func(int) bool { return true },
		ProcessStartedAt: func(_ context.Context, pid int) (time.Time, bool) { return parentStarted, pid == os.Getppid() },
		HTTPClient:       &http.Client{Transport: sandboxTransport{}},
	}, "hooks", "agy", "post-tool-use"); err != nil {
		t.Fatal(err)
	}
	laterDrains.Lock()
	launches := slices.Clone(laterDrains.launches)
	laterDrains.Unlock()
	takeLaterDrains()
	want := strconv.Itoa(os.Getppid()) + ":" + strconv.FormatInt(parentStarted.UnixNano(), 10)
	if !slices.Equal(launches, []string{want}) {
		t.Fatalf("later drain fenced to %v, want the hook's agy parent %q", launches, want)
	}

	// Without the parent's start time there is no safe fence: no later drain.
	if _, _, err := executeCLI(t, Deps{
		In: strings.NewReader(`{}`), ProcessAlive: func(int) bool { return true },
		ProcessStartedAt: func(context.Context, int) (time.Time, bool) { return time.Time{}, false },
		HTTPClient:       &http.Client{Transport: sandboxTransport{}},
	}, "hooks", "agy", "post-tool-use"); err != nil {
		t.Fatal(err)
	}
	if got := takeLaterDrains(); len(got) != 0 {
		t.Fatalf("started an unfenced later drain: %v", got)
	}
}

// agy Chat launches without a queue token (its approval changes per turn), so
// its hooks must leave the queue alone, neither delivering nor refusing.
func TestAHookWithoutAQueueTokenLeavesTheQueueAlone(t *testing.T) {
	agySession(t, "")
	daemon := startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	writeQueueItem(t, queue, "1-a.json", []string{"send", "--session", "o", "--message", "x"})
	t.Setenv(agy.SandboxQueueTokenEnv, "")
	takeLaterDrains()
	runAgyHook(t, workspace, &http.Client{Transport: sandboxTransport{}})
	if got := daemon.paths(); len(got) != 0 {
		t.Fatalf("delivered %v", got)
	}
	if items := queuedItems(t, queue); len(items) != 1 {
		t.Fatalf("the entry must stay for its own launch, queue = %+v", items)
	}
	if _, err := os.Stat(filepath.Join(queue, "results")); !os.IsNotExist(err) {
		t.Fatalf("no result may be written: %v", err)
	}
	if got := takeLaterDrains(); len(got) != 0 {
		t.Fatalf("started a later drain without a queue identity: %v", got)
	}
}

// Only a launch AO gave the queue to may deliver. agy Chat gets no token; a
// host an older AO started (a reattached Chat server included, under any
// binary name) holds a token in the old format; neither delivers, and neither
// does a token AO's key did not issue to this session.
func TestOnlyALaunchAOGaveTheQueueDelivers(t *testing.T) {
	for name, token := range map[string]func(t *testing.T) string{
		"older AO's token": func(t *testing.T) string {
			key, err := os.ReadFile(filepath.Join(os.Getenv("AO_DATA_DIR"), "runtime", "agy", "queue.key"))
			if err != nil {
				t.Fatal(err)
			}
			mac := hmac.New(sha256.New, key)
			_, _ = mac.Write([]byte("agy-sandbox-queue\x00w-1"))
			return hex.EncodeToString(mac.Sum(nil))
		},
		"made-up token": func(*testing.T) string { return agy.SandboxQueueTokenPrefix + strings.Repeat("a", 64) },
		"another session's token": func(*testing.T) string {
			env := map[string]string{"AO_SESSION_ID": "w-2"}
			agy.New().AugmentRuntimeEnv(env, os.Getenv("AO_DATA_DIR"))
			return env[agy.SandboxQueueTokenEnv]
		},
		"no key": func(t *testing.T) string {
			if err := os.Remove(filepath.Join(os.Getenv("AO_DATA_DIR"), "runtime", "agy", "queue.key")); err != nil {
				t.Fatal(err)
			}
			return testQueueToken
		},
	} {
		t.Run(name, func(t *testing.T) {
			agySession(t, "")
			daemon := startQueueDaemon(t, 0)
			workspace, queue := agyWorkspace(t)
			// The sandboxed `ao` writes the launch's own token into its entry.
			launchToken := token(t)
			t.Setenv(agy.SandboxQueueTokenEnv, launchToken)
			writeRawQueueItem(t, queue, "1-a.json", sandboxQueueItem{Version: 1, SessionID: "w-1", Token: launchToken, Args: []string{"send", "--session", "o", "--message", "x"}, QueuedAt: time.Now()})
			takeLaterDrains()
			runAgyHook(t, workspace, &http.Client{Transport: sandboxTransport{}})
			runAgyHook(t, workspace, nil)
			if got := daemon.paths(); len(got) != 0 {
				t.Fatalf("an untrusted launch delivered %v", got)
			}
			if items := queuedItems(t, queue); len(items) != 1 {
				t.Fatalf("queue = %+v", items)
			}
			if got := takeLaterDrains(); len(got) != 0 {
				t.Fatalf("an untrusted launch started a later drain: %v", got)
			}

			// A later drain carrying that launch's environment stops too.
			shortRetries(t)
			t.Setenv(sandboxQueueLaunchEnv, "4242:"+strconv.FormatInt(agyStarted.UnixNano(), 10))
			alive, startedAt := launchDeps(true, agyStarted)
			if _, _, err := executeCLI(t, Deps{In: strings.NewReader(""), ProcessAlive: alive, ProcessStartedAt: startedAt}, "hooks", "agy", "drain-later"); err != nil {
				t.Fatal(err)
			}
			if got := daemon.paths(); len(got) != 0 {
				t.Fatalf("a later drain for an untrusted launch delivered %v", got)
			}
			if _, err := os.Stat(filepath.Join(os.Getenv("AO_DATA_DIR"), "runtime", "agy", "queue.key")); name == "no key" && !os.IsNotExist(err) {
				t.Fatalf("the hook created a queue key: %v", err)
			}
		})
	}
}

// takeDrainLock holds the delivery lock of the queue folder, as a drain by
// another process (or another session sharing the worktree) would.
func takeDrainLock(t *testing.T, queue string) *os.File {
	t.Helper()
	info, err := os.Stat(queue)
	if err != nil {
		t.Fatal(err)
	}
	name, ok := sandboxQueueDrainLockName(info)
	if !ok {
		t.Fatal("no lock name for the queue folder")
	}
	lock, ok := sandboxQueueLock(name)
	if !ok {
		t.Fatal("could not take the queue folder's delivery lock")
	}
	return lock
}

// A relaunched session must not find its later drain blocked by the old
// launch's, still asleep: the old one gives up at its next round, and the
// replacement's entries would be stranded.
func TestARelaunchStartsItsOwnLaterDrain(t *testing.T) {
	agySession(t, "")
	shortRetries(t)
	daemon := startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "x"})
	old, ok := sandboxQueueLock(sandboxQueueRetryLockName("w-1", 4141, agyStarted.Add(-time.Hour).UnixNano()))
	if !ok {
		t.Fatal("could not take the old launch's retry lock")
	}
	defer func() { _ = old.Close() }()
	t.Setenv(sandboxQueueLaunchEnv, "4242:"+strconv.FormatInt(agyStarted.UnixNano(), 10))
	alive, startedAt := launchDeps(true, agyStarted)
	t.Chdir(filepath.Join(workspace, ".agents"))
	if _, _, err := executeCLI(t, Deps{In: strings.NewReader(""), ProcessAlive: alive, ProcessStartedAt: startedAt}, "hooks", "agy", "drain-later"); err != nil {
		t.Fatal(err)
	}
	if got := daemon.paths(); !slices.Equal(got, []string{"/api/v1/reports"}) {
		t.Fatalf("the replacement launch's later drain delivered %v", got)
	}
	locks, _ := filepath.Glob(filepath.Join(os.Getenv("AO_DATA_DIR"), "runtime", "agy", "queue-locks", "w-1.4242-*"))
	if len(locks) != 0 {
		t.Fatalf("a finished later drain left its lock file: %v", locks)
	}
}

// A later drain checks its launch again once it holds the delivery lock, so
// a drain held up while its launch was replaced does not deliver for the
// replacement.
func TestALaterDrainRechecksItsLaunchUnderTheLock(t *testing.T) {
	agySession(t, "")
	shortRetries(t)
	daemon := startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "x"})
	t.Setenv(sandboxQueueLaunchEnv, "4242:"+strconv.FormatInt(agyStarted.UnixNano(), 10))
	_, startedAt := launchDeps(true, agyStarted)
	checks := 0
	alive := func(pid int) bool {
		if pid != 4242 {
			return true
		}
		checks++
		return checks == 1 // replaced right after the first check
	}
	t.Chdir(filepath.Join(workspace, ".agents"))
	if _, _, err := executeCLI(t, Deps{In: strings.NewReader(""), ProcessAlive: alive, ProcessStartedAt: startedAt}, "hooks", "agy", "drain-later"); err != nil {
		t.Fatal(err)
	}
	if got := daemon.paths(); len(got) != 0 {
		t.Fatalf("a later drain delivered after its launch was replaced: %v", got)
	}
	if items := queuedItems(t, queue); len(items) != 1 {
		t.Fatalf("queue = %+v", items)
	}
}

// A reused worktree's queue can hold another session's entries. A drain
// leaves them, neither running nor reporting them, and does not wait on them;
// and while another session's drain holds the folder, it touches nothing,
// not even that drain's claimed entry.
func TestAHookLeavesAnotherSessionsEntries(t *testing.T) {
	agySession(t, "")
	daemon := startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	writeRawQueueItem(t, queue, "1-theirs.json", sandboxQueueItem{Version: 1, SessionID: "w-2", Token: agy.SandboxQueueTokenPrefix + strings.Repeat("2", 64), Args: []string{"send", "--session", "o", "--message", "theirs"}, QueuedAt: time.Now()})
	writeQueueItem(t, queue, "2-mine.json", []string{"report", "--checkpoint", "--note", "mine"})

	// Their drain is under way: it holds the folder and has claimed an entry.
	writeRawQueueItem(t, queue, sandboxQueueClaimed+"0-active.json", sandboxQueueItem{Version: 1, SessionID: "w-2", Token: agy.SandboxQueueTokenPrefix + strings.Repeat("2", 64), Args: []string{"send", "--session", "o", "--message", "active"}, QueuedAt: time.Now()})
	theirs := takeDrainLock(t, queue)
	takeLaterDrains()
	runAgyHook(t, workspace, nil)
	if got := daemon.paths(); len(got) != 0 {
		t.Fatalf("delivered while another session's drain held the folder: %v", got)
	}
	if _, err := os.Stat(filepath.Join(queue, sandboxQueueClaimed+"0-active.json")); err != nil {
		t.Fatalf("another session's active claim was settled: %v", err)
	}
	if _, err := os.Stat(filepath.Join(queue, "results")); !os.IsNotExist(err) {
		t.Fatalf("results written while another drain held the folder: %v", err)
	}
	_ = theirs.Close()
	if err := os.Remove(filepath.Join(queue, sandboxQueueClaimed+"0-active.json")); err != nil {
		t.Fatal(err)
	}

	takeLaterDrains()
	runAgyHook(t, workspace, nil)
	if got := daemon.paths(); !slices.Equal(got, []string{"/api/v1/reports"}) {
		t.Fatalf("delivered %v, want only this session's report", got)
	}
	items := queuedItems(t, queue)
	if len(items) != 1 || items[0].SessionID != "w-2" {
		t.Fatalf("another session's entry must stay queued, queue = %+v", items)
	}
	if _, err := os.Stat(filepath.Join(queue, "results", "1-theirs.txt")); !os.IsNotExist(err) {
		t.Fatalf("another session's entry was reported: %v", err)
	}
	if got := takeLaterDrains(); len(got) != 0 {
		t.Fatalf("started a later drain for another session's entry: %v", got)
	}
}

// An entry this session queued under an older Orchestrator's token format
// is reported, never run: no hook of this Orchestrator can tell whether an agy
// Terminal or Chat launch queued it.
func TestAnEntryQueuedBeforeTheUpgradeIsReportedNotRun(t *testing.T) {
	agySession(t, "")
	daemon := startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	writeRawQueueItem(t, queue, "1-a.json", sandboxQueueItem{Version: 1, SessionID: "w-1", Token: strings.Repeat("ab", 32), Args: []string{"send", "--session", "o", "--message", "x"}, QueuedAt: time.Now()})
	runAgyHook(t, workspace, nil)
	if got := daemon.paths(); len(got) != 0 {
		t.Fatalf("delivered %v", got)
	}
	if result := readResult(t, queue, "1-a.json"); !strings.Contains(result, "not run") || !strings.Contains(result, "queued before an Orchestrator upgrade") {
		t.Fatalf("result = %q", result)
	}
	if items := queuedItems(t, queue); len(items) != 0 {
		t.Fatalf("queue = %+v", items)
	}
}

// While another session's drain holds the worktree's queue, this session's
// entry may be one that drain skips or has not seen. The hook counts it as
// left and starts a later drain, which keeps trying until the folder is free.
func TestALaterDrainOutlastsAnotherSessionsDrain(t *testing.T) {
	agySession(t, "")
	shortRetries(t)
	daemon := startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "x"})
	theirs := takeDrainLock(t, queue)
	takeLaterDrains()
	runAgyHook(t, workspace, nil)
	if got := takeLaterDrains(); len(got) != 1 {
		t.Fatalf("the hook found the folder busy and started no later drain: %v", got)
	}

	sleeps := 0
	t.Setenv(sandboxQueueLaunchEnv, "4242:"+strconv.FormatInt(agyStarted.UnixNano(), 10))
	alive, startedAt := launchDeps(true, agyStarted)
	t.Chdir(filepath.Join(workspace, ".agents"))
	_, _, err := executeCLI(t, Deps{
		In: strings.NewReader(""), ProcessAlive: alive, ProcessStartedAt: startedAt,
		Sleep: func(time.Duration) {
			sleeps++
			if sleeps == 2 {
				_ = theirs.Close() // their drain finishes
			}
		},
	}, "hooks", "agy", "drain-later")
	if err != nil {
		t.Fatal(err)
	}
	if got := daemon.paths(); !slices.Equal(got, []string{"/api/v1/reports"}) {
		t.Fatalf("delivered %v, want the report once the folder was free", got)
	}
}

// A later drain the previous release started keeps running after an upgrade
// under its per-session lock. While it holds that lock, this release neither
// delivers for that session nor settles that drain's live claims.
func TestDrainsRespectThePreviousReleasesLock(t *testing.T) {
	t.Run("this session", func(t *testing.T) {
		agySession(t, "")
		daemon := startQueueDaemon(t, 0)
		workspace, queue := agyWorkspace(t)
		writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "x"})
		writeQueueItem(t, queue, sandboxQueueClaimed+"0-live.json", []string{"send", "--session", "o", "--message", "live"})
		old, ok := sandboxQueueLock("w-1.drain")
		if !ok {
			t.Fatal("could not take the previous release's lock")
		}
		defer func() { _ = old.Close() }()
		takeLaterDrains()
		runAgyHook(t, workspace, nil)
		if got := daemon.paths(); len(got) != 0 {
			t.Fatalf("delivered while the previous release was draining: %v", got)
		}
		if _, err := os.Stat(filepath.Join(queue, sandboxQueueClaimed+"0-live.json")); err != nil {
			t.Fatalf("the old drain's live claim was settled: %v", err)
		}
		if got := takeLaterDrains(); len(got) != 1 {
			t.Fatalf("no later drain to deliver once the old one ends: %v", got)
		}
	})
	t.Run("another session", func(t *testing.T) {
		agySession(t, "")
		daemon := startQueueDaemon(t, 0)
		workspace, queue := agyWorkspace(t)
		writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "x"})
		writeRawQueueItem(t, queue, sandboxQueueClaimed+"0-live.json", sandboxQueueItem{Version: 1, SessionID: "w-2", Token: strings.Repeat("ab", 32), Args: []string{"send", "--session", "o", "--message", "live"}, QueuedAt: time.Now()})
		writeRawQueueItem(t, queue, sandboxQueueClaimed+"0-stale.json", sandboxQueueItem{Version: 1, SessionID: "w-3", Token: strings.Repeat("ab", 32), Args: []string{"send", "--session", "o", "--message", "stale"}, QueuedAt: time.Now()})
		old, ok := sandboxQueueLock("w-2.drain")
		if !ok {
			t.Fatal("could not take the previous release's lock")
		}
		defer func() { _ = old.Close() }()
		runAgyHook(t, workspace, nil)
		if got := daemon.paths(); !slices.Equal(got, []string{"/api/v1/reports"}) {
			t.Fatalf("delivered %v, want this session's report", got)
		}
		if _, err := os.Stat(filepath.Join(queue, sandboxQueueClaimed+"0-live.json")); err != nil {
			t.Fatalf("another session's live claim was settled: %v", err)
		}
		if result := readResult(t, queue, "0-stale.json"); !strings.Contains(result, "interrupted") {
			t.Fatalf("a claim no drain holds must still be reported; result = %q", result)
		}
	})
}

// Session ids have no length limit; every launch still gets a later-drain
// lock.
func TestALongSessionIDStillGetsARetryLock(t *testing.T) {
	agySession(t, "")
	long := strings.Repeat("p", 240) + "-1"
	lock, ok := sandboxQueueLock(sandboxQueueRetryLockName(long, 4242, agyStarted.UnixNano()))
	if !ok {
		t.Fatal("no retry lock for a long session id")
	}
	_ = lock.Close()
	if sandboxQueueRetryLockName(long, 4242, 1) == sandboxQueueRetryLockName(long+"x", 4242, 1) {
		t.Fatal("different sessions share a retry lock")
	}
}

// startSessionLookupDaemon is startQueueDaemon that also answers GET /api/v1/sessions/<target>.
func startSessionLookupDaemon(t *testing.T, target string, status int, body string) *queueDaemon {
	t.Helper()
	cfg := setConfigEnv(t)
	// A new data folder has a new key; reissue the session's token under it.
	if os.Getenv(agy.SandboxQueueTokenEnv) != "" {
		useQueueToken(t)
	}
	d := &queueDaemon{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		d.mu.Lock()
		d.requests = append(d.requests, queueDaemonRequest{path: r.URL.Path, caller: r.Header.Get(caller.Header), body: string(raw)})
		d.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/sessions/"+target {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}))
	t.Cleanup(srv.Close)
	writeRunFileFor(t, cfg, srv)
	return d
}

// deliverQueuedSend runs the hook once on a queued ao send from w-1 (proj-a) to o-2.
func deliverQueuedSend(t *testing.T, status int, body string, client *http.Client) (daemon *queueDaemon, workspace, queue string) {
	t.Helper()
	agySession(t, "")
	daemon = startSessionLookupDaemon(t, "o-2", status, body)
	// After the daemon: setConfigEnv clears AO_PROJECT_ID.
	t.Setenv("AO_PROJECT_ID", "proj-a")
	workspace, queue = agyWorkspace(t)
	writeQueueItem(t, queue, "1-a.json", []string{"send", "--session", "o-2", "--message", "hello"})
	runAgyHook(t, workspace, client)
	return daemon, workspace, queue
}

// assertQueuedSendNotRun checks the send was refused for reason and left the queue.
func assertQueuedSendNotRun(t *testing.T, daemon *queueDaemon, queue, reason string) {
	t.Helper()
	if got := daemon.paths(); slices.Contains(got, "/api/v1/sessions/o-2/send") {
		t.Fatalf("the message was sent: %v", got)
	}
	if items := queuedItems(t, queue); len(items) != 0 {
		t.Fatalf("a refused entry must leave the queue, queue = %+v", items)
	}
	if result := readResult(t, queue, "1-a.json"); !strings.Contains(result, "not run") || !strings.Contains(result, reason) {
		t.Fatalf("result = %q, want not run: %s", result, reason)
	}
}

func TestAQueuedSendToAnotherProjectIsNotRun(t *testing.T) {
	daemon, _, queue := deliverQueuedSend(t, http.StatusOK, `{"session":{"id":"o-2","projectId":"proj-b"}}`, nil)
	assertQueuedSendNotRun(t, daemon, queue, "the target session is in another project")
}

func TestAQueuedSendInTheWorkersProjectIsDelivered(t *testing.T) {
	daemon, _, queue := deliverQueuedSend(t, http.StatusOK, `{"session":{"id":"o-2","projectId":"proj-a"}}`, nil)
	if got := daemon.paths(); !slices.Equal(got, []string{"/api/v1/sessions/o-2", "/api/v1/sessions/o-2/send"}) {
		t.Fatalf("delivered %v, want the lookup of o-2 and then the send", got)
	}
	if result := readResult(t, queue, "1-a.json"); !strings.Contains(result, "exit: 0") {
		t.Fatalf("result = %q", result)
	}
	if items := queuedItems(t, queue); len(items) != 0 {
		t.Fatalf("a delivered entry stays queued: %+v", items)
	}
}

func TestAQueuedSendToAnUnknownSessionIsNotRun(t *testing.T) {
	daemon, _, queue := deliverQueuedSend(t, http.StatusNotFound, `{"message":"Unknown session","code":"SESSION_NOT_FOUND"}`, nil)
	assertQueuedSendNotRun(t, daemon, queue, "Orchestrator does not know the target session")
}

func TestAQueuedSendIsNotRunWhenTheLookupFails(t *testing.T) {
	daemon, _, queue := deliverQueuedSend(t, http.StatusInternalServerError, `{"message":"boom","code":"INTERNAL"}`, nil)
	assertQueuedSendNotRun(t, daemon, queue, "Orchestrator could not say which project the target session is in")
	// Refused, not kept for another try: the lookup was made once.
	if got := daemon.paths(); !slices.Equal(got, []string{"/api/v1/sessions/o-2"}) {
		t.Fatalf("requests = %v, want one lookup", got)
	}
}

func TestAQueuedSendIsNotRunWithoutTheTargetsProject(t *testing.T) {
	daemon, _, queue := deliverQueuedSend(t, http.StatusOK, `{"session":{"id":"o-2"}}`, nil)
	assertQueuedSendNotRun(t, daemon, queue, "Orchestrator could not say which project the target session is in")
}

func TestAQueuedSendIsNotRunWhenTheDaemonNamesAnotherSession(t *testing.T) {
	daemon, _, queue := deliverQueuedSend(t, http.StatusOK, `{"session":{"id":"o-3","projectId":"proj-a"}}`, nil)
	assertQueuedSendNotRun(t, daemon, queue, "name the target session by its id")
}

// refuseLookupTransport refuses only the GET to path, as a stopped daemon would.
type refuseLookupTransport struct{ path string }

func (r refuseLookupTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodGet && req.URL.Path == r.path {
		return sandboxTransport{}.RoundTrip(req)
	}
	return http.DefaultTransport.RoundTrip(req)
}

func TestAQueuedSendWaitsWhileTheLookupCannotReachTheDaemon(t *testing.T) {
	takeLaterDrains()
	// Only the lookup is refused, so a send without it would still reach the daemon.
	daemon, workspace, queue := deliverQueuedSend(t, http.StatusOK, `{"session":{"id":"o-2","projectId":"proj-a"}}`,
		&http.Client{Transport: refuseLookupTransport{path: "/api/v1/sessions/o-2"}})
	if got := daemon.paths(); len(got) != 0 {
		t.Fatalf("requests = %v, want none while the lookup cannot connect", got)
	}
	if items := queuedItems(t, queue); len(items) != 1 {
		t.Fatalf("the entry must wait for the next hook, queue = %+v", items)
	}
	if _, err := os.Stat(filepath.Join(queue, "results", "1-a.txt")); !os.IsNotExist(err) {
		t.Fatalf("an entry kept for the next hook has no result yet: %v", err)
	}
	if got := takeLaterDrains(); len(got) != 1 {
		t.Fatalf("a kept entry needs a later drain, got %v", got)
	}

	// The next hook reaches the daemon and delivers it.
	runAgyHook(t, workspace, nil)
	if got := daemon.paths(); !slices.Equal(got, []string{"/api/v1/sessions/o-2", "/api/v1/sessions/o-2/send"}) {
		t.Fatalf("delivered %v, want the lookup and then the send", got)
	}
	if result := readResult(t, queue, "1-a.json"); !strings.Contains(result, "exit: 0") {
		t.Fatalf("result = %q", result)
	}
}

// makeAgySettingsUnreadable leaves agy's settings.json present but unreadable.
func makeAgySettingsUnreadable(t *testing.T, how string) {
	t.Helper()
	dir := filepath.Join(os.Getenv("GEMINI_HOME"), agy.CLIStorageDir)
	path := filepath.Join(dir, "settings.json")
	switch how {
	case "folder":
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	case "no read permission":
		if os.Geteuid() == 0 {
			t.Skip("root reads a file without read permission")
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatalf("unknown way %q", how)
	}
}

func TestAQueuedCommandIsNotRunWhenAgySettingsCannotBeRead(t *testing.T) {
	for _, how := range []string{"folder", "no read permission"} {
		t.Run(how, func(t *testing.T) {
			agySession(t, "")
			makeAgySettingsUnreadable(t, how)
			daemon := startQueueDaemon(t, 0)
			workspace, queue := agyWorkspace(t)
			writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "x"})
			runAgyHook(t, workspace, nil)
			if got := daemon.paths(); len(got) != 0 {
				t.Fatalf("delivered %v", got)
			}
			if result := readResult(t, queue, "1-a.json"); !strings.Contains(result, "not run") || !strings.Contains(result, "agy settings.json is unreadable") {
				t.Fatalf("result = %q", result)
			}
		})
	}
}

func TestACommandIsNotQueuedWhenAgySettingsCannotBeRead(t *testing.T) {
	for _, how := range []string{"folder", "no read permission"} {
		t.Run(how, func(t *testing.T) {
			agySession(t, "")
			makeAgySettingsUnreadable(t, how)
			workspace, queue := agyWorkspace(t)
			if _, err := runInSandbox(t, workspace, sandboxTransport{}, "report", "--checkpoint", "--note", "x"); err == nil {
				t.Fatal("succeeded; want the original error")
			}
			if items := queuedItems(t, queue); len(items) != 0 {
				t.Fatalf("queued %+v", items)
			}
		})
	}
}
