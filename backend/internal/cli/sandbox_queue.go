//go:build !windows

package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/agy"
)

// agy's sandbox (Auto mode, agy's default) blocks every network connection,
// the local daemon included, so an Orchestrator command a worker runs there
// fails to connect. When that happens in an agy workspace, the command's
// arguments are written to the workspace's queue folder instead
// (queueSandboxedCommand). AO's agy hook, which agy runs outside the sandbox
// after every step, delivers them (drainSandboxQueue).
//
// The queue is written by the sandboxed worker, so the hook trusts nothing in
// it: each entry is checked against sandboxQueueCommands and the rules in
// validateSandboxQueueArgs, and runs in this process as the hook's own session
// against this machine's daemon. Only Orchestrator's own CLI code runs; the
// worker's text is passed as arguments, never to a shell.

// sandboxQueueCommands are the commands a worker's standing instructions ask
// it to run that only act as, or report for, its own session. Reads such as
// `ao decision ls` cannot be queued because their answer would come too late.
var sandboxQueueCommands = map[string]bool{
	"ao report":               true,
	"ao decision raise":       true,
	"ao decision decide":      true,
	"ao decision carried-out": true,
	"ao decision outcome":     true,
	"ao send":                 true,
	"ao session claim-pr":     true,
	"ao review trigger":       true,
	"ao artifact add":         true,
}

const (
	sandboxQueueResultsDir = "results"
	sandboxQueueClaimed    = ".claimed-"
	sandboxQueueMaxBytes   = 64 << 10
	sandboxQueueMaxArgs    = 64
	sandboxQueuePerHook    = 10
	sandboxQueueHookBudget = 20 * time.Second // agy stops a hook after 30s
	sandboxQueueKeep       = 50
	sandboxQueueStaleClaim = 10 * time.Minute
)

var sandboxQueueItemName = regexp.MustCompile(`^[0-9A-Za-z_-][0-9A-Za-z._-]{0,95}\.json$`)

type sandboxQueueItem struct {
	Version  int       `json:"version"`
	Args     []string  `json:"args"`
	Dir      string    `json:"dir,omitempty"`
	QueuedAt time.Time `json:"queuedAt"`
}

// validateSandboxQueueArgs reports why args may not run from the queue, or
// nil. It is the single check for both writing and delivering an entry.
func validateSandboxQueueArgs(deps Deps, args []string, sessionID string) error {
	if len(args) == 0 || len(args) > sandboxQueueMaxArgs {
		return errors.New("no command, or too many arguments")
	}
	for _, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		switch name {
		case "--url", "--host", "--all-hosts":
			return fmt.Errorf("%s reaches another machine; queued commands only reach this machine's Orchestrator", name)
		}
	}
	deps.Out, deps.Err, deps.In = io.Discard, io.Discard, strings.NewReader("")
	root := NewRootCommand(deps)
	cmd, rest, err := root.Find(args)
	if err != nil || cmd == root {
		return errors.New("not an Orchestrator command")
	}
	path := cmd.CommandPath()
	if !sandboxQueueCommands[path] {
		return fmt.Errorf("%q is not one of the commands Orchestrator runs for agy's sandbox", path)
	}
	if err := cmd.ParseFlags(rest); err != nil {
		return err
	}
	positional := cmd.Flags().Args()
	switch path {
	case "ao report":
		if done, _ := cmd.Flags().GetBool("done"); done {
			return errors.New("--done runs the project's Verify steps on this machine, so it still needs the person's approval")
		}
	case "ao session claim-pr":
		if len(positional) == 2 && positional[0] != sessionID {
			return errors.New("a queued claim can only be for this session")
		}
	case "ao review trigger":
		target, _ := cmd.Flags().GetString("session")
		if len(positional) > 0 {
			target = positional[0]
		}
		if target != "" && target != sessionID {
			return errors.New("a queued review can only be for this session")
		}
	}
	return nil
}

// queueSandboxedCommand queues the command that just failed when agy's sandbox
// is what stopped it, and reports whether it did. A command it does not queue
// keeps its original error.
func queueSandboxedCommand(deps Deps, executed *cobra.Command, args []string, runErr error, requests *daemonRequests) bool {
	if executed == nil || !sandboxQueueCommands[executed.CommandPath()] {
		return false
	}
	// Only a command that provably delivered nothing is queued, so running it
	// later cannot repeat what the daemon already did. A stopped daemon keeps
	// its own message; a remote target is never queued.
	if errors.Is(runErr, errDaemonNotRunning) || !requests.nothingReachedDaemon(runErr) || strings.TrimSpace(os.Getenv("AO_URL")) != "" {
		return false
	}
	sessionID := strings.TrimSpace(os.Getenv("AO_SESSION_ID"))
	if !sessionIDPattern.MatchString(sessionID) || validateSandboxQueueArgs(deps, args, sessionID) != nil {
		return false
	}
	cwd, err := os.Getwd()
	if err != nil {
		return false
	}
	queue := findSandboxQueue(cwd)
	if queue == "" {
		return false
	}
	name, err := writeSandboxQueueItem(queue, sandboxQueueItem{Version: 1, Args: args, Dir: cwd, QueuedAt: deps.Now().UTC()}, deps.Now())
	if err != nil {
		return false
	}
	result := filepath.Join(queue, sandboxQueueResultsDir, strings.TrimSuffix(name, ".json")+".txt")
	_, _ = fmt.Fprintf(deps.Out, "Orchestrator can't be reached from agy's sandbox, so this command is queued.\n"+
		"Orchestrator runs it as this session as soon as this step ends; its output will be in %s\n", result)
	return true
}

// findSandboxQueue returns the queue folder of the agy workspace containing
// dir, or "".
func findSandboxQueue(dir string) string {
	for {
		queue := filepath.Join(dir, ".agents", agy.SandboxQueueDirName)
		if isPlainDir(queue) {
			if info, err := os.Lstat(filepath.Join(queue, agy.SandboxQueueMarker)); err == nil && info.Mode().IsRegular() {
				return queue
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return ""
		}
		dir = parent
	}
}

func isPlainDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

func writeSandboxQueueItem(queue string, item sandboxQueueItem, now time.Time) (string, error) {
	raw, err := json.Marshal(item)
	if err != nil {
		return "", err
	}
	suffix := make([]byte, 4)
	if _, err := rand.Read(suffix); err != nil {
		return "", err
	}
	name := now.UTC().Format("20060102T150405.000000000") + "-" + hex.EncodeToString(suffix) + ".json"
	tmp, err := os.CreateTemp(queue, ".tmp-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	return name, os.Rename(tmp.Name(), filepath.Join(queue, name))
}

// drainSandboxQueue delivers this agy workspace's queued commands. agy runs
// hooks from the workspace's .agents folder, so the queue is found from the
// hook's own working directory, never from anything the worker wrote. agy may
// run a hook twice at once; each entry is claimed by renaming it first.
func (c *commandContext) drainSandboxQueue(ctx context.Context, sessionID string) {
	agents, err := os.Getwd()
	if err != nil || filepath.Base(agents) != ".agents" {
		return
	}
	queue := filepath.Join(agents, agy.SandboxQueueDirName)
	if !isPlainDir(queue) {
		return
	}
	entries, err := os.ReadDir(queue)
	if err != nil {
		return
	}
	var pending []string
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case strings.HasPrefix(name, sandboxQueueClaimed):
			c.expireStaleClaim(queue, name)
		case sandboxQueueItemName.MatchString(name):
			pending = append(pending, name)
		}
	}
	if len(pending) == 0 {
		return
	}
	slices.Sort(pending)
	// The hook reports to this machine's daemon, and so does what it runs.
	_ = os.Unsetenv("AO_URL")
	_ = os.Unsetenv("AO_TOKEN")
	workspace := filepath.Dir(agents)
	deadline := c.deps.Now().Add(sandboxQueueHookBudget)
	for i, name := range pending {
		if i >= sandboxQueuePerHook || !c.deps.Now().Before(deadline) || ctx.Err() != nil {
			break
		}
		claimed := filepath.Join(queue, sandboxQueueClaimed+name)
		if os.Rename(filepath.Join(queue, name), claimed) != nil {
			continue // another hook took it
		}
		result, retry := c.deliverSandboxQueueItem(ctx, claimed, workspace, sessionID)
		if retry {
			_ = os.Rename(claimed, filepath.Join(queue, name))
			break
		}
		writeSandboxQueueResult(queue, name, result)
		_ = os.Remove(claimed)
	}
	pruneSandboxQueueResults(queue)
}

// deliverSandboxQueueItem runs one claimed entry and returns its result text,
// or retry when it provably reached nothing, so the entry waits for the next
// hook. An entry whose outcome is uncertain is reported, never run again.
func (c *commandContext) deliverSandboxQueueItem(ctx context.Context, claimed, workspace, sessionID string) (string, bool) {
	command := ""
	notRun := func(reason string) (string, bool) { return command + "not run: " + reason + "\n", false }
	info, err := os.Lstat(claimed)
	if err != nil || !info.Mode().IsRegular() {
		return notRun("the queued entry is not a regular file")
	}
	if info.Size() > sandboxQueueMaxBytes {
		return notRun("the queued entry is too large")
	}
	raw, err := os.ReadFile(claimed) //nolint:gosec // claimed entry inside the hook's own queue folder
	if err != nil {
		return notRun(err.Error())
	}
	var item sandboxQueueItem
	if err := json.Unmarshal(raw, &item); err != nil || item.Version != 1 {
		return notRun("the queued entry is not readable")
	}
	command = "$ ao " + quoteArgs(item.Args) + "\n"
	if err := validateSandboxQueueArgs(c.deps, item.Args, sessionID); err != nil {
		return notRun(err.Error())
	}
	dir := workspace
	if isInsideDir(workspace, item.Dir) {
		dir = item.Dir
	}
	previous, err := os.Getwd()
	if err != nil {
		return notRun(err.Error())
	}
	if err := os.Chdir(dir); err != nil {
		return notRun(err.Error())
	}
	defer func() { _ = os.Chdir(previous) }()

	var out bytes.Buffer
	deps, requests := trackDaemonRequests(c.deps)
	deps.Out, deps.Err, deps.In = &out, &out, strings.NewReader("")
	root := NewRootCommand(deps)
	root.SetArgs(item.Args)
	runErr := root.ExecuteContext(ctx)
	if errors.Is(runErr, errDaemonUnavailable) {
		if requests.nothingReachedDaemon(runErr) {
			return "", true
		}
		// The daemon may have acted before the connection broke. Running it
		// again could repeat that, for example a second steer message.
		return command + "outcome unknown: the connection to Orchestrator broke after the request may have arrived, so it was not run again. Check before repeating it.\n" + out.String() + runErr.Error() + "\n", false
	}
	if runErr != nil {
		out.WriteString(runErr.Error() + "\n")
	}
	return command + "exit: " + strconv.Itoa(ExitCode(runErr)) + "\n" + out.String(), false
}

// daemonRequests counts the daemon API requests that got an answer, so a
// failed command can tell whether the daemon may already have acted on it.
type daemonRequests struct {
	base     http.RoundTripper
	answered atomic.Int32
}

func (t *daemonRequests) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	resp, err := base.RoundTrip(req)
	if err == nil && strings.HasPrefix(req.URL.Path, "/api/") {
		t.answered.Add(1)
	}
	return resp, err
}

// trackDaemonRequests returns deps whose HTTP client counts answered API
// requests.
func trackDaemonRequests(deps Deps) (Deps, *daemonRequests) {
	client := http.Client{}
	if deps.HTTPClient != nil {
		client = *deps.HTTPClient
	}
	requests := &daemonRequests{base: client.Transport}
	client.Transport = requests
	deps.HTTPClient = &client
	return deps, requests
}

// nothingReachedDaemon reports whether a failed command provably delivered
// nothing: no API request got an answer, and it failed because the daemon is
// not running or a connection was never made. A failure after the request was
// sent, such as a lost response, is not proof.
func (t *daemonRequests) nothingReachedDaemon(err error) bool {
	if t == nil || t.answered.Load() > 0 {
		return false
	}
	if errors.Is(err, errDaemonNotRunning) {
		return true
	}
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}

// expireStaleClaim settles an entry a hook claimed but never finished, for
// example because agy stopped the hook. It may have run, so it is reported,
// not run again.
func (c *commandContext) expireStaleClaim(queue, claimedName string) {
	path := filepath.Join(queue, claimedName)
	info, err := os.Lstat(path)
	if err != nil || c.deps.Now().Sub(info.ModTime()) < sandboxQueueStaleClaim {
		return
	}
	name := strings.TrimPrefix(claimedName, sandboxQueueClaimed)
	if sandboxQueueItemName.MatchString(name) {
		writeSandboxQueueResult(queue, name, "interrupted: Orchestrator's hook stopped while running this command, so it may or may not have run. Check before repeating it.\n")
	}
	_ = os.Remove(path)
}

func isInsideDir(root, path string) bool {
	if path == "" || !filepath.IsAbs(path) {
		return false
	}
	resolvedRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return false
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(resolvedRoot, resolved)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func quoteArgs(args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = strconv.Quote(arg)
	}
	return strings.Join(quoted, " ")
}

// writeSandboxQueueResult writes a result file for the entry name. It never
// follows a symlink: the results folder and the file are created by the hook,
// or skipped.
func writeSandboxQueueResult(queue, name, text string) {
	results := filepath.Join(queue, sandboxQueueResultsDir)
	if err := os.Mkdir(results, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return
	}
	if !isPlainDir(results) {
		return
	}
	path := filepath.Join(results, strings.TrimSuffix(name, ".json")+".txt")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // inside the hook's own queue folder
	if err != nil {
		return
	}
	_, _ = f.WriteString(text)
	_ = f.Close()
}

// pruneSandboxQueueResults keeps the newest sandboxQueueKeep results.
func pruneSandboxQueueResults(queue string) {
	results := filepath.Join(queue, sandboxQueueResultsDir)
	if !isPlainDir(results) {
		return
	}
	entries, err := os.ReadDir(results)
	if err != nil {
		return
	}
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".txt") {
			names = append(names, entry.Name())
		}
	}
	slices.Sort(names)
	for len(names) > sandboxQueueKeep {
		_ = os.Remove(filepath.Join(results, names[0]))
		names = names[1:]
	}
}
