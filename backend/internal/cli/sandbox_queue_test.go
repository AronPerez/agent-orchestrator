//go:build !windows

package cli

import (
	"context"
	"encoding/json"
	"errors"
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

const testQueueToken = "0123456789abcdef0123456789abcdef"

// laterDrains records the later drains a hook starts; no test may start the
// real one, which would run this test binary as `ao hooks agy drain-later`.
var laterDrains struct {
	sync.Mutex
	dirs     []string
	launches []string
}

// realProcessCommandLine is the production reader, kept before init stubs it.
var realProcessCommandLine = processCommandLine

// agyCommandLine is the command line tests report for the hook's agy parent:
// an agy Terminal launch unless a test says otherwise.
var agyCommandLine = struct {
	sync.Mutex
	line string
	err  error
}{line: "/usr/local/bin/agy --add-dir /ws --mode auto"}

func setAgyCommandLine(t *testing.T, line string, err error) {
	t.Helper()
	agyCommandLine.Lock()
	previous, previousErr := agyCommandLine.line, agyCommandLine.err
	agyCommandLine.line, agyCommandLine.err = line, err
	agyCommandLine.Unlock()
	t.Cleanup(func() {
		agyCommandLine.Lock()
		agyCommandLine.line, agyCommandLine.err = previous, previousErr
		agyCommandLine.Unlock()
	})
}

func init() {
	processCommandLine = func(context.Context, int) (string, error) {
		agyCommandLine.Lock()
		defer agyCommandLine.Unlock()
		return agyCommandLine.line, agyCommandLine.err
	}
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
	t.Setenv(agy.SandboxQueueTokenEnv, testQueueToken)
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
		"no session":           {env: map[string]string{"AO_SESSION_ID": ""}, args: []string{"report", "--checkpoint", "--note", "x"}},
		"deny rule":            {settings: `{"permissions":{"deny":["command(ao send)"]}}`, args: []string{"send", "--session", "o", "--message", "x"}},
		"ask rule":             {settings: `{"permissions":{"ask":["command(/usr/local/bin/ao)"]}}`, args: []string{"report", "--checkpoint", "--note", "x"}},
		"wildcard rule":        {settings: `{"permissions":{"ask":["unsandboxed(*)"]}}`, args: []string{"report", "--checkpoint", "--note", "x"}},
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
	// tracks, and one an earlier session left behind.
	writeRawQueueItem(t, queue, "11-checkout.json", sandboxQueueItem{Version: 1, Args: []string{"report", "--checkpoint", "--note", "x"}})
	writeRawQueueItem(t, queue, "12-other-session.json", sandboxQueueItem{Version: 1, SessionID: "w-0", Token: "fedcba9876543210fedcba9876543210", Args: []string{"report", "--checkpoint", "--note", "x"}})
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
		"01-done.json":          "--done",
		"09-denied.json":        "deny rule command(ao send)",
		"10-stdin.json":         "standard input",
		"11-checkout.json":      "not queued by this session's current agy launch",
		"12-other-session.json": "not queued by this session's current agy launch",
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
	// Another process holds this session's delivery lock, which lives under
	// AO's data directory where the worker cannot replace it.
	lock, ok := sandboxQueueLock("w-1", "drain")
	if !ok {
		t.Fatal("could not take the session's delivery lock")
	}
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

func TestOnlyOneLaterDrainRunsPerSession(t *testing.T) {
	agySession(t, "")
	shortRetries(t)
	daemon := startQueueDaemon(t, 0)
	workspace, queue := agyWorkspace(t)
	writeQueueItem(t, queue, "1-a.json", []string{"report", "--checkpoint", "--note", "x"})
	lock, ok := sandboxQueueLock("w-1", "retry")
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

func TestIsAgyChatServer(t *testing.T) {
	for line, want := range map[string]bool{
		"/Users/me/.local/bin/agy acp --app-data-dir antigravity-acp":                true,
		"/opt/agy/agy_acp_server --stdio":                                            true,
		"/Users/me/.local/bin/agy --add-dir /ws --mode auto --prompt-interactive go": false,
		"/Users/me/.local/bin/agy --add-dir /ws --conversation abc":                  false,
		"": false,
	} {
		if got := isAgyChatServer(line); got != want {
			t.Errorf("isAgyChatServer(%q) = %v, want %v", line, got, want)
		}
	}
}

// A Chat host reattached after an upgrade may still carry a queue token and an
// inherited Auto mode; its hooks and later drains must not deliver.
func TestAChatHostNeverDelivers(t *testing.T) {
	for name, c := range map[string]struct {
		line string
		err  error
	}{
		"agy acp":            {line: "/usr/local/bin/agy acp --app-data-dir antigravity-acp"},
		"agy_acp_server":     {line: "/opt/agy/agy_acp_server"},
		"unreadable command": {err: errors.New("ps failed")},
	} {
		t.Run(name, func(t *testing.T) {
			agySession(t, "")
			daemon := startQueueDaemon(t, 0)
			workspace, queue := agyWorkspace(t)
			writeQueueItem(t, queue, "1-a.json", []string{"send", "--session", "o", "--message", "x"})
			setAgyCommandLine(t, c.line, c.err)
			takeLaterDrains()
			runAgyHook(t, workspace, &http.Client{Transport: sandboxTransport{}})
			runAgyHook(t, workspace, nil)
			if got := daemon.paths(); len(got) != 0 {
				t.Fatalf("a Chat host delivered %v", got)
			}
			if items := queuedItems(t, queue); len(items) != 1 {
				t.Fatalf("queue = %+v", items)
			}
			if got := takeLaterDrains(); len(got) != 0 {
				t.Fatalf("a Chat host started a later drain: %v", got)
			}

			// A later drain fenced to that host stops too.
			shortRetries(t)
			t.Setenv(sandboxQueueLaunchEnv, "4242:"+strconv.FormatInt(agyStarted.UnixNano(), 10))
			alive, startedAt := launchDeps(true, agyStarted)
			if _, _, err := executeCLI(t, Deps{In: strings.NewReader(""), ProcessAlive: alive, ProcessStartedAt: startedAt}, "hooks", "agy", "drain-later"); err != nil {
				t.Fatal(err)
			}
			if got := daemon.paths(); len(got) != 0 {
				t.Fatalf("a later drain for a Chat host delivered %v", got)
			}
		})
	}
}

// The hook runs outside agy's sandbox with the session's PATH, which may put
// a worker-writable folder first; reading a command line must never run a
// program found through PATH.
func TestReadingACommandLineIgnoresPATH(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	if err := os.WriteFile(filepath.Join(dir, "ps"), []byte("#!/bin/sh\ntouch "+marker+"\necho agy acp\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	line, err := realProcessCommandLine(context.Background(), os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a ps found through PATH ran outside the sandbox")
	}
	if !strings.Contains(line, filepath.Base(os.Args[0])) || isAgyChatServer(line) {
		t.Fatalf("command line = %q, want this test binary's", line)
	}
}
