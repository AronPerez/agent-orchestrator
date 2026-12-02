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
	"io/fs"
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
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// agy's sandbox (Auto mode, agy's default) blocks every network connection,
// the local daemon included, so an Orchestrator command a worker runs there
// fails to connect. When that happens in an agy workspace, the command's
// arguments are written to the workspace's queue folder instead
// (queueSandboxedCommand). AO's agy hook, which agy runs outside the sandbox
// after every step, delivers them (drainSandboxQueue).
//
// The queue is writable by the sandboxed worker, so the hook trusts nothing in
// it. An entry runs only if it carries this launch's session and token (so a
// file from the checkout or an earlier session never runs), the session's
// approval mode already lets the worker run commands without asking, no agy
// deny or ask rule of the person's covers it, and it passes
// validateSandboxQueueArgs. It then runs in this process through
// Orchestrator's own CLI code as the hook's session, against this machine's
// daemon. Every file operation goes through a root opened from the hook's own
// working directory, so a swapped symlink cannot point it elsewhere.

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
	sandboxQueueLock       = ".lock"
	sandboxQueueClaimed    = ".claimed-"
	sandboxQueueMaxBytes   = 64 << 10
	sandboxQueueMaxArgs    = 64
	sandboxQueuePerHook    = 10
	sandboxQueueKeep       = 50
)

// sandboxQueueHookBudget bounds a hook's deliveries: agy stops a hook after
// 30s. Tests shorten it.
var sandboxQueueHookBudget = 20 * time.Second

var sandboxQueueItemName = regexp.MustCompile(`^[0-9A-Za-z_-][0-9A-Za-z._-]{0,95}\.json$`)

type sandboxQueueItem struct {
	Version   int       `json:"version"`
	SessionID string    `json:"sessionId"`
	Token     string    `json:"token"`
	Args      []string  `json:"args"`
	QueuedAt  time.Time `json:"queuedAt"`
}

// sandboxQueueIdentity is the session and launch token a queue entry must
// carry, from the environment AO launched agy with.
func sandboxQueueIdentity() (sessionID, token string, ok bool) {
	sessionID = strings.TrimSpace(os.Getenv("AO_SESSION_ID"))
	token = strings.TrimSpace(os.Getenv(agy.SandboxQueueTokenEnv))
	return sessionID, token, sessionIDPattern.MatchString(sessionID) && len(token) >= 32
}

// sandboxQueueModeAllows reports whether the session's approval mode already
// lets the worker run commands without asking. Under any other mode the queue
// would skip an approval, so nothing is queued or run.
func sandboxQueueModeAllows() bool {
	switch domain.PermissionMode(strings.TrimSpace(os.Getenv("AO_PERMISSION_MODE"))) {
	case domain.PermissionModeAuto, domain.PermissionModeBypassPermissions:
		return true
	default:
		return false
	}
}

// validateSandboxQueueArgs reports why args may not run from the queue, or
// nil. It is the single check for both writing and delivering an entry.
func validateSandboxQueueArgs(deps Deps, args []string, sessionID string) error {
	if len(args) == 0 || len(args) > sandboxQueueMaxArgs {
		return errors.New("no command, or too many arguments")
	}
	for _, arg := range args {
		name, value, hasValue := strings.Cut(arg, "=")
		switch {
		case name == "--url" || name == "--host" || name == "--all-hosts":
			return fmt.Errorf("%s reaches another machine; queued commands only reach this machine's Orchestrator", name)
		case arg == "-" || (hasValue && value == "-"):
			return errors.New("it reads standard input, which is gone by the time a queued command runs")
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

// agyRuleRestricts reports a deny or ask rule in the person's agy settings
// that covers `ao <args>`, run as a command or outside the sandbox. A queued
// command runs without agy seeing it, so such a rule must stop it instead.
// Matching is conservative: a rule with a wildcard anywhere counts.
func agyRuleRestricts(args []string) string {
	home, err := agy.GeminiHome(nil)
	if err != nil {
		return ""
	}
	raw, err := os.ReadFile(filepath.Join(home, agy.CLIStorageDir, "settings.json")) //nolint:gosec // agy's own settings path
	if err != nil {
		return ""
	}
	var settings struct {
		Permissions map[string][]string `json:"permissions"`
	}
	if json.Unmarshal(raw, &settings) != nil {
		return "agy settings.json is unreadable"
	}
	command := append([]string{"ao"}, args...)
	for _, list := range []string{"deny", "ask"} {
		for _, rule := range settings.Permissions[list] {
			body, ok := strings.CutPrefix(strings.TrimSpace(rule), "command(")
			if !ok {
				body, ok = strings.CutPrefix(strings.TrimSpace(rule), "unsandboxed(")
			}
			body, closed := strings.CutSuffix(body, ")")
			if !ok || !closed {
				continue
			}
			if strings.Contains(body, "*") || ruleCovers(strings.Fields(body), command) {
				return "the person's agy " + list + " rule " + strings.TrimSpace(rule)
			}
		}
	}
	return ""
}

func ruleCovers(rule, command []string) bool {
	if len(rule) == 0 || len(rule) > len(command) {
		return false
	}
	if filepath.Base(rule[0]) != "ao" {
		return false
	}
	return slices.Equal(rule[1:], command[1:len(rule)])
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
	sessionID, token, ok := sandboxQueueIdentity()
	if !ok || !sandboxQueueModeAllows() || validateSandboxQueueArgs(deps, args, sessionID) != nil || agyRuleRestricts(args) != "" {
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
	name, err := writeSandboxQueueItem(queue, sandboxQueueItem{Version: 1, SessionID: sessionID, Token: token, Args: args, QueuedAt: deps.Now().UTC()}, deps.Now())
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
		if info, err := os.Lstat(queue); err == nil && info.IsDir() {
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
// hooks from the workspace's .agents folder, so the queue is opened from the
// hook's own working directory, never from a path the worker wrote. agy may
// run a hook twice at once: the first takes the queue's lock and the other
// returns, so entries run one at a time, in order.
func (c *commandContext) drainSandboxQueue(ctx context.Context, sessionID string) {
	agentsPath, err := os.Getwd()
	if err != nil || filepath.Base(agentsPath) != ".agents" {
		return
	}
	agents, err := os.OpenRoot(".")
	if err != nil {
		return
	}
	defer func() { _ = agents.Close() }()
	queue, err := openVerifiedRoot(agents, agy.SandboxQueueDirName)
	if err != nil {
		return
	}
	defer func() { _ = queue.Close() }()
	pending, claimed := listSandboxQueue(queue)
	if len(pending) == 0 && len(claimed) == 0 {
		return
	}
	lock, err := queue.OpenFile(sandboxQueueLock, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return
	}
	defer func() { _ = lock.Close() }()
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return // another hook is delivering
	}
	pending, claimed = listSandboxQueue(queue)
	// With the lock held, a claimed entry belongs to a hook that stopped
	// mid-delivery. It may have run, so it is reported, never run again.
	for _, name := range claimed {
		writeSandboxQueueResult(queue, strings.TrimPrefix(name, sandboxQueueClaimed),
			"interrupted: Orchestrator's hook stopped while running this command, so it may or may not have run. Check before repeating it.\n")
		_ = queue.Remove(name)
	}
	// The hook reports to this machine's daemon, and so does what it runs.
	_ = os.Unsetenv("AO_URL")
	_ = os.Unsetenv("AO_TOKEN")
	workspace := filepath.Dir(agentsPath)
	deadline := c.deps.Now().Add(sandboxQueueHookBudget)
	ran := 0
	for _, name := range pending {
		if ran >= sandboxQueuePerHook || !c.deps.Now().Before(deadline) || ctx.Err() != nil {
			break
		}
		claimedName := sandboxQueueClaimed + name
		if queue.Rename(name, claimedName) != nil {
			continue
		}
		dctx, cancel := context.WithDeadline(ctx, deadline)
		result, didRun, retry := c.deliverSandboxQueueItem(dctx, queue, claimedName, workspace, sessionID)
		cancel()
		if didRun {
			ran++
		}
		if retry {
			_ = queue.Rename(claimedName, name)
			break
		}
		writeSandboxQueueResult(queue, name, result)
		_ = queue.Remove(claimedName)
	}
	pruneSandboxQueueResults(queue)
}

// beforeQueueRootOpen lets a test swap a folder between the two steps of
// openVerifiedRoot.
var beforeQueueRootOpen func()

// openVerifiedRoot opens parent's subfolder name as a root and proves it is
// the real folder, not a symlink. os.Root follows a symlink that stays inside
// its root, so a worker swapping ao-queue for a link to "." would otherwise
// make .agents itself, hooks.json included, look like the queue. Lstat records
// the folder itself without following a link; the opened root must be that
// same directory, so a swap between the two fails the check.
func openVerifiedRoot(parent *os.Root, name string) (*os.Root, error) {
	want, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !want.IsDir() {
		return nil, errors.New("not a folder")
	}
	if beforeQueueRootOpen != nil {
		beforeQueueRootOpen()
	}
	root, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	got, err := root.Stat(".")
	if err != nil || !os.SameFile(want, got) {
		_ = root.Close()
		return nil, errors.New("the folder changed while it was opened")
	}
	return root, nil
}

// listSandboxQueue returns the queue's pending entries in order and any
// claimed ones.
func listSandboxQueue(queue *os.Root) (pending, claimed []string) {
	dir, err := queue.Open(".")
	if err != nil {
		return nil, nil
	}
	defer func() { _ = dir.Close() }()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, nil
	}
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case strings.HasPrefix(name, sandboxQueueClaimed) && sandboxQueueItemName.MatchString(strings.TrimPrefix(name, sandboxQueueClaimed)):
			claimed = append(claimed, name)
		case sandboxQueueItemName.MatchString(name):
			pending = append(pending, name)
		}
	}
	slices.Sort(pending)
	return pending, claimed
}

// deliverSandboxQueueItem runs one claimed entry and returns its result text
// and whether it ran, or retry when it provably reached nothing, so the entry
// waits for the next hook. An entry whose outcome is uncertain is reported,
// never run again. Refused entries do not count toward the hook's limit.
func (c *commandContext) deliverSandboxQueueItem(ctx context.Context, queue *os.Root, claimed, workspace, sessionID string) (result string, ran, retry bool) {
	command := ""
	notRun := func(reason string) (string, bool, bool) { return command + "not run: " + reason + "\n", false, false }
	f, err := queue.OpenFile(claimed, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return notRun("the queued entry is not a regular file")
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > sandboxQueueMaxBytes {
		_ = f.Close()
		return notRun("the queued entry is not a small regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, sandboxQueueMaxBytes))
	_ = f.Close()
	if err != nil {
		return notRun(err.Error())
	}
	var item sandboxQueueItem
	if err := json.Unmarshal(raw, &item); err != nil || item.Version != 1 {
		return notRun("the queued entry is not readable")
	}
	command = "$ ao " + quoteArgs(item.Args) + "\n"
	_, token, ok := sandboxQueueIdentity()
	if !ok || item.SessionID != sessionID || item.Token != token {
		return notRun("it was not queued by this session's current agy launch")
	}
	if !sandboxQueueModeAllows() {
		return notRun("this session asks before commands; run the ao command directly so the person can approve it")
	}
	if err := validateSandboxQueueArgs(c.deps, item.Args, sessionID); err != nil {
		return notRun(err.Error())
	}
	if rule := agyRuleRestricts(item.Args); rule != "" {
		return notRun(rule + " covers it; run the ao command directly so agy can apply the rule")
	}
	previous, err := os.Getwd()
	if err != nil {
		return notRun(err.Error())
	}
	if err := os.Chdir(workspace); err != nil {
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
			return "", true, true
		}
		// The daemon may have acted before the connection broke or the hook's
		// time ran out. Running it again could repeat that, for example a
		// second steer message.
		return command + "outcome unknown: the request may have reached Orchestrator before it failed, so it was not run again. Check before repeating it.\n" + out.String() + runErr.Error() + "\n", true, false
	}
	if runErr != nil {
		out.WriteString(runErr.Error() + "\n")
	}
	return command + "exit: " + strconv.Itoa(ExitCode(runErr)) + "\n" + out.String(), true, false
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
// sent, such as a lost response or a timeout, is not proof.
func (t *daemonRequests) nothingReachedDaemon(err error) bool {
	if t == nil || t.answered.Load() > 0 {
		return false
	}
	if errors.Is(err, errDaemonNotRunning) {
		return true
	}
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial" && !errors.Is(err, context.DeadlineExceeded)
}

func quoteArgs(args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = strconv.Quote(arg)
	}
	return strings.Join(quoted, " ")
}

// writeSandboxQueueResult writes the result file for the entry name inside
// the queue's results folder, creating it, and never following a symlink.
func writeSandboxQueueResult(queue *os.Root, name, text string) {
	if err := queue.Mkdir(sandboxQueueResultsDir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return
	}
	results, err := openVerifiedRoot(queue, sandboxQueueResultsDir)
	if err != nil {
		return
	}
	defer func() { _ = results.Close() }()
	f, err := results.OpenFile(strings.TrimSuffix(name, ".json")+".txt", os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return
	}
	_, _ = f.WriteString(text)
	_ = f.Close()
}

// pruneSandboxQueueResults keeps the newest sandboxQueueKeep results.
func pruneSandboxQueueResults(queue *os.Root) {
	results, err := openVerifiedRoot(queue, sandboxQueueResultsDir)
	if err != nil {
		return
	}
	defer func() { _ = results.Close() }()
	dir, err := results.Open(".")
	if err != nil {
		return
	}
	entries, err := dir.ReadDir(-1)
	_ = dir.Close()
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
		_ = results.Remove(names[0])
		names = names[1:]
	}
}
