//go:build !windows

package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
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
	aoprocess "github.com/aoagents/agent-orchestrator/backend/internal/process"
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
// deny or ask rule of the person's covers it (an agy settings file that is
// there but cannot be read stops it too), and it passes
// validateSandboxQueueArgs. A queued `ao send` also reaches only a session
// the daemon places in the worker's own project (queuedSendRefusal). It then
// runs in this process through Orchestrator's own CLI code as the hook's
// session, against this machine's daemon. Every file operation goes through a
// root opened from the hook's own working directory, so a swapped symlink
// cannot point it elsewhere.

// sandboxQueueCommands are the commands a worker's standing instructions ask
// it to run that only act as, or report for, its own session. `ao send`
// messages another session, so a queued one reaches only sessions in the
// worker's own project. Reads such as `ao decision ls` cannot be queued
// because their answer would come too late.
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
	sandboxQueueKeep       = 50
)

// sandboxQueueHookBudget bounds a hook's deliveries: agy stops a hook after
// 30s. Tests shorten it.
var sandboxQueueHookBudget = 20 * time.Second

// A later drain retries entries a hook could not deliver, every
// sandboxQueueRetryEvery for sandboxQueueRetries rounds (about 10 minutes),
// so a command queued while the daemon was down still reaches it when the
// agent goes quiet. Tests shorten it.
var (
	sandboxQueueRetryEvery = 30 * time.Second
	sandboxQueueRetries    = 20
)

// sandboxQueueLaunchEnv names the agy process a later drain serves, as
// "<pid>:<start time in Unix nanoseconds>". The drain stops as soon as that
// process is gone: a new launch, for example after the session's approval
// mode changed, must not have its entries run under the old launch's mode.
const sandboxQueueLaunchEnv = "AO_AGY_QUEUE_LAUNCH"

// startLaterDrain starts the detached process that runs later drains from
// the agy workspace's .agents folder, fenced to launch. Tests replace it.
var startLaterDrain = func(agentsDir, launch string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := aoprocess.Command(exe, "hooks", "agy", "drain-later")
	cmd.Dir = agentsDir
	cmd.Env = append(os.Environ(), sandboxQueueLaunchEnv+"="+launch)
	// Its own session, so it outlives the hook agy started.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}

var sandboxQueueItemName = regexp.MustCompile(`^[0-9A-Za-z_-][0-9A-Za-z._-]{0,95}\.json$`)

type sandboxQueueItem struct {
	Version   int      `json:"version"`
	SessionID string   `json:"sessionId"`
	Token     string   `json:"token"`
	Args      []string `json:"args"`
	// Dir is the folder the command ran in, relative to the workspace, so a
	// relative argument such as --file call.json means the same file.
	Dir      string    `json:"dir,omitempty"`
	QueuedAt time.Time `json:"queuedAt"`
}

// sandboxQueueIdentity is the session and launch token a queue entry must
// carry, from the environment AO launched agy with. Only a token in this AO's
// format counts: an older launch's token would queue entries no hook of this
// AO delivers, so that launch keeps agy's approval prompt instead.
func sandboxQueueIdentity() (sessionID, token string, ok bool) {
	sessionID = strings.TrimSpace(os.Getenv("AO_SESSION_ID"))
	token = strings.TrimSpace(os.Getenv(agy.SandboxQueueTokenEnv))
	return sessionID, token, sessionIDPattern.MatchString(sessionID) &&
		strings.HasPrefix(token, agy.SandboxQueueTokenPrefix) && len(token) >= 32+len(agy.SandboxQueueTokenPrefix)
}

// trustedQueueLaunch reports whether this process belongs to an agy launch AO
// gave the queue to: its token must be the one AO's key issues to sessionID.
// agy Chat launches get no token, and a host an older AO started (Chat
// included) holds a token in the old format, so neither delivers. This is the
// launch's identity from AO itself, not a guess from process names.
func trustedQueueLaunch(sessionID string) bool {
	envSession, token, ok := sandboxQueueIdentity()
	return ok && envSession == sessionID &&
		agy.ValidSessionQueueToken(strings.TrimSpace(os.Getenv("AO_DATA_DIR")), sessionID, token)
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
		// A file that exists but cannot be read may hold a rule.
		if errors.Is(err, fs.ErrNotExist) {
			return ""
		}
		return "agy settings.json is unreadable"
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
	dir, err := filepath.Rel(filepath.Dir(filepath.Dir(queue)), cwd)
	if err != nil || !filepath.IsLocal(dir) {
		dir = ""
	}
	item := sandboxQueueItem{Version: 1, SessionID: sessionID, Token: token, Args: args, Dir: dir, QueuedAt: deps.Now().UTC()}
	name, err := writeSandboxQueueItem(queue, item, deps.Now())
	if err != nil {
		return false // too large, or not writable: the original error stands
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
	// The hook refuses a larger entry, so it must not be reported as queued.
	if len(raw) > sandboxQueueMaxBytes {
		return "", errors.New("the command is too large to queue")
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

// drainSandboxQueue delivers this agy workspace's queued commands from an agy
// hook and, when some are left, starts a later drain so they are not stranded
// if the agent goes quiet.
func (c *commandContext) drainSandboxQueue(ctx context.Context, sessionID string) {
	// agy runs hooks as its own children, so the parent is this launch's agy
	// process.
	agyPID := os.Getppid()
	if !c.drainSandboxQueueOnce(ctx, sessionID, nil) {
		return
	}
	// Without the launch's start time there is no safe fence, so no retry.
	started, ok := c.deps.ProcessStartedAt(ctx, agyPID)
	if !ok {
		return
	}
	if agents, err := os.Getwd(); err == nil {
		_ = startLaterDrain(agents, strconv.Itoa(agyPID)+":"+strconv.FormatInt(started.UnixNano(), 10))
	}
}

// parseLaunch splits a launch ("<pid>:<start ns>").
func parseLaunch(launch string) (pid int, started int64, ok bool) {
	pidText, startText, found := strings.Cut(launch, ":")
	pid, err := strconv.Atoi(pidText)
	if !found || err != nil || pid <= 1 {
		return 0, 0, false
	}
	started, err = strconv.ParseInt(startText, 10, 64)
	return pid, started, err == nil && started > 0
}

// launchStillRunning reports whether the agy process named by launch
// ("<pid>:<start ns>") is still the one running.
func (c *commandContext) launchStillRunning(ctx context.Context, launch string) bool {
	pid, want, ok := parseLaunch(launch)
	if !ok || !c.deps.ProcessAlive(pid) {
		return false
	}
	started, ok := c.deps.ProcessStartedAt(ctx, pid)
	return ok && started.UnixNano() == want
}

// drainSandboxQueueLater is the detached later drain: it retries every
// sandboxQueueRetryEvery until the queue is empty or sandboxQueueRetries
// rounds pass. Only one runs per launch. The lock is the launch's own, not the
// session's, so a relaunch of the session starts its own later drain at once
// instead of finding the old launch's still asleep and giving up; the old one
// stops at its next round, when it sees its launch is gone.
func (c *commandContext) drainSandboxQueueLater(ctx context.Context, sessionID string) {
	launch := os.Getenv(sandboxQueueLaunchEnv)
	pid, started, ok := parseLaunch(launch)
	if !ok {
		return
	}
	lock, ok := sandboxQueueLock(sandboxQueueRetryLockName(sessionID, pid, started))
	if !ok {
		return
	}
	defer func() {
		// Per-launch locks would pile up; the file goes with the drain.
		_ = os.Remove(lock.Name())
		_ = lock.Close()
	}()
	// Only for the launch that queued: its approval mode is the one this
	// process inherited. Checked again under the delivery lock, before each
	// entry.
	current := func() bool { return ctx.Err() == nil && c.launchStillRunning(ctx, launch) }
	for range sandboxQueueRetries {
		c.deps.Sleep(sandboxQueueRetryEvery)
		if !current() || !c.drainSandboxQueueOnce(ctx, sessionID, current) {
			return
		}
	}
}

// sandboxQueueRetryLockName names the later-drain lock of one agy launch.
// Session ids have no length limit, so the session is named by a hash.
func sandboxQueueRetryLockName(sessionID string, pid int, started int64) string {
	sum := sha256.Sum256([]byte(sessionID))
	return "retry-" + hex.EncodeToString(sum[:16]) + "-" + strconv.Itoa(pid) + "-" + strconv.FormatInt(started, 10)
}

// sandboxQueueLockName allows names whose lock file fits a file name.
var sandboxQueueLockName = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._-]{0,249}$`)

// sandboxQueueLock takes a non-blocking lock under AO's data directory, which
// the sandboxed worker cannot write, so it cannot unlink or replace it. It
// reports false when another process holds it.
func sandboxQueueLock(name string) (*os.File, bool) {
	dataDir := strings.TrimSpace(os.Getenv("AO_DATA_DIR"))
	if !filepath.IsAbs(dataDir) || !sandboxQueueLockName.MatchString(name) {
		return nil, false
	}
	dir := filepath.Join(dataDir, "runtime", "agy", "queue-locks")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, false
	}
	lock, err := os.OpenFile(filepath.Join(dir, name+".lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // AO-owned data path
	if err != nil {
		return nil, false
	}
	if syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		_ = lock.Close()
		return nil, false
	}
	return lock, true
}

// lockSandboxQueueFolder takes the delivery lock of the opened queue folder.
func lockSandboxQueueFolder(queue *os.Root) (*os.File, bool) {
	info, err := queue.Stat(".")
	if err != nil {
		return nil, false
	}
	name, ok := sandboxQueueDrainLockName(info)
	if !ok {
		return nil, false
	}
	return sandboxQueueLock(name)
}

// takeLegacyDrainLock takes the delivery lock the previous release used for
// sessionID ("<session>.drain"). A later drain that release started keeps
// running for up to sandboxQueueRetries rounds after an upgrade, holding only
// that lock; while it does, its claims are live. It reports false when such a
// drain holds it. A name too long for a lock file was never usable, so no
// drain can hold it.
func takeLegacyDrainLock(sessionID string) (release func(), free bool) {
	name := sessionID + ".drain"
	if !sessionIDPattern.MatchString(sessionID) || !sandboxQueueLockName.MatchString(name) {
		return func() {}, true
	}
	lock, ok := sandboxQueueLock(name)
	if !ok {
		return nil, false
	}
	return func() { _ = lock.Close() }, true
}

// sandboxQueueDrainLockName names the delivery lock of the queue folder
// described by info. It belongs to the folder, not the session: a reused
// worktree's queue is shared by every session that has used it, and their
// drains must not overlap. The folder's device and inode name it, so another
// path to the same folder takes the same lock.
func sandboxQueueDrainLockName(info os.FileInfo) (string, bool) {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", false
	}
	return "queue-" + strconv.FormatUint(uint64(stat.Dev), 10) + "-" + strconv.FormatUint(stat.Ino, 10) + ".drain", true //nolint:gosec,unconvert // Dev is int32 on Darwin
}

// drainSandboxQueueOnce delivers what it can and reports whether entries are
// left. agy runs hooks from the workspace's .agents folder, so the queue is
// opened from this process's working directory, never from a path the worker
// wrote. Deliveries run one at a time per queue folder, under its lock, in
// order. current, when set, must still hold before each entry: a later drain
// passes whether its launch is still the one running.
func (c *commandContext) drainSandboxQueueOnce(ctx context.Context, sessionID string, current func() bool) (left bool) {
	// Not a launch AO gave the queue to (agy Chat, a launch without a token,
	// or one an older AO started): leave the queue alone rather than refusing
	// another launch's entries.
	if !trustedQueueLaunch(sessionID) {
		return false
	}
	agentsPath, err := os.Getwd()
	if err != nil || filepath.Base(agentsPath) != ".agents" {
		return false
	}
	agents, err := os.OpenRoot(".")
	if err != nil {
		return false
	}
	defer func() { _ = agents.Close() }()
	queue, err := openVerifiedRoot(agents, agy.SandboxQueueDirName)
	if err != nil {
		return false
	}
	defer func() { _ = queue.Close() }()
	pending, claimed := listSandboxQueue(queue)
	if len(pending) == 0 && len(claimed) == 0 {
		return false
	}
	// While another drain holds the folder (another session sharing the
	// worktree, or this release's drain of an older launch), this session's
	// entries may be ones that drain skips or has not seen, so they count as
	// left, for a later drain to retry.
	lock, ok := lockSandboxQueueFolder(queue)
	if !ok {
		return true
	}
	defer func() { _ = lock.Close() }()
	release, free := takeLegacyDrainLock(sessionID)
	if !free {
		return true // the previous release is still draining this session
	}
	defer release()
	if current != nil && !current() {
		return false
	}
	pending, claimed = listSandboxQueue(queue)
	// With the folder's lock held, no delivery is under way, so a claimed
	// entry belongs to one that stopped midway. It may have run, so it is
	// reported, never run again.
	for _, name := range claimed {
		settleInterruptedClaim(queue, name, sessionID)
	}
	// The hook reports to this machine's daemon, and so does what it runs.
	_ = os.Unsetenv("AO_URL")
	_ = os.Unsetenv("AO_TOKEN")
	workspace := filepath.Dir(agentsPath)
	deadline := c.deps.Now().Add(sandboxQueueHookBudget)
	ran, done := 0, 0
	for _, name := range pending {
		if ran >= sandboxQueuePerHook || !c.deps.Now().Before(deadline) || ctx.Err() != nil || (current != nil && !current()) {
			break
		}
		claimedName := sandboxQueueClaimed + name
		if queue.Rename(name, claimedName) != nil {
			done++
			continue
		}
		dctx, cancel := context.WithDeadline(ctx, deadline)
		d := c.deliverSandboxQueueItem(dctx, queue, claimedName, workspace, sessionID)
		cancel()
		if d.ran {
			ran++
		}
		if d.anotherSession {
			// Another session's, in a reused worktree: its own hook delivers
			// it. It is put back untouched and is not this session's to wait
			// for.
			_ = queue.Rename(claimedName, name)
			done++
			continue
		}
		if d.retry {
			_ = queue.Rename(claimedName, name)
			break
		}
		writeSandboxQueueResult(queue, name, d.result)
		_ = queue.Remove(claimedName)
		done++
	}
	pruneSandboxQueueResults(queue)
	return done < len(pending)
}

// settleInterruptedClaim reports a claimed entry no delivery is running, and
// removes it. A claim another session's drain from the previous release still
// holds is live, under that release's per-session lock, so it is left alone.
func settleInterruptedClaim(queue *os.Root, name, sessionID string) {
	if item, err := readSandboxQueueItem(queue, name); err == nil && item.SessionID != sessionID {
		release, free := takeLegacyDrainLock(item.SessionID)
		if !free {
			return
		}
		defer release()
	}
	writeSandboxQueueResult(queue, strings.TrimPrefix(name, sandboxQueueClaimed),
		"interrupted: Orchestrator's hook stopped while running this command, so it may or may not have run. Check before repeating it.\n")
	_ = queue.Remove(name)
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

// readSandboxQueueItem reads one queue entry. A FIFO or device would block a
// plain open, so the type is checked first and the open does not block if the
// entry is swapped in between.
func readSandboxQueueItem(queue *os.Root, name string) (sandboxQueueItem, error) {
	var item sandboxQueueItem
	notSmallFile := errors.New("the queued entry is not a small regular file")
	if info, err := queue.Lstat(name); err != nil || !info.Mode().IsRegular() {
		return item, notSmallFile
	}
	f, err := queue.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return item, notSmallFile
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > sandboxQueueMaxBytes {
		return item, notSmallFile
	}
	raw, err := io.ReadAll(io.LimitReader(f, sandboxQueueMaxBytes))
	if err != nil {
		return item, err
	}
	if err := json.Unmarshal(raw, &item); err != nil || item.Version != 1 {
		return item, errors.New("the queued entry is not readable")
	}
	return item, nil
}

// sandboxDelivery is what became of one claimed entry.
type sandboxDelivery struct {
	result string // written to results/
	ran    bool   // counts toward the hook's limit; refused entries do not
	// retry: it provably reached nothing, so it waits for the next hook.
	retry bool
	// anotherSession: queued by another session that used this worktree;
	// left for that session's own hook, neither run nor reported.
	anotherSession bool
}

// deliverSandboxQueueItem runs one claimed entry. An entry whose outcome is
// uncertain is reported, never run again.
func (c *commandContext) deliverSandboxQueueItem(ctx context.Context, queue *os.Root, claimed, workspace, sessionID string) sandboxDelivery {
	command := ""
	notRun := func(reason string) sandboxDelivery {
		return sandboxDelivery{result: command + "not run: " + reason + "\n"}
	}
	item, err := readSandboxQueueItem(queue, claimed)
	if err != nil {
		return notRun(err.Error())
	}
	command = "$ ao " + quoteArgs(item.Args) + "\n"
	if item.SessionID != sessionID && sessionIDPattern.MatchString(item.SessionID) {
		return sandboxDelivery{anotherSession: true}
	}
	_, token, ok := sandboxQueueIdentity()
	switch {
	case ok && item.SessionID == sessionID && item.Token == token:
	case item.SessionID == sessionID && item.Token != "" && !strings.HasPrefix(item.Token, agy.SandboxQueueTokenPrefix):
		// Queued under the token format of an Orchestrator before an upgrade.
		// No hook of this Orchestrator can tell whether an agy Terminal or
		// Chat launch queued it, so it is never run.
		return notRun("it was queued before an Orchestrator upgrade, by a launch this Orchestrator cannot verify. Check whether it is still needed and run it again if so")
	default:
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
	reason, retry := c.queuedSendRefusal(ctx, item.Args)
	if retry {
		return sandboxDelivery{retry: true}
	}
	if reason != "" {
		return notRun(reason)
	}
	restore, err := enterQueuedDir(workspace, item.Dir)
	if err != nil {
		return notRun("its folder is not inside the workspace: " + err.Error())
	}
	defer restore()

	var out bytes.Buffer
	deps, requests := trackDaemonRequests(c.deps)
	deps.Out, deps.Err, deps.In = &out, &out, strings.NewReader("")
	root := NewRootCommand(deps)
	root.SetArgs(item.Args)
	runErr := root.ExecuteContext(ctx)
	if errors.Is(runErr, errDaemonUnavailable) {
		if requests.nothingReachedDaemon(runErr) {
			return sandboxDelivery{ran: true, retry: true}
		}
		// The daemon may have acted before the connection broke or the hook's
		// time ran out. Running it again could repeat that, for example a
		// second steer message.
		return sandboxDelivery{ran: true, result: command + "outcome unknown: the request may have reached Orchestrator before it failed, so it was not run again. Check before repeating it.\n" + out.String() + runErr.Error() + "\n"}
	}
	if runErr != nil {
		out.WriteString(runErr.Error() + "\n")
	}
	return sandboxDelivery{ran: true, result: command + "exit: " + strconv.Itoa(ExitCode(runErr)) + "\n" + out.String()}
}

// queuedSendRefusal refuses a queued ao send unless its target is in AO_PROJECT_ID.
func (c *commandContext) queuedSendRefusal(ctx context.Context, args []string) (reason string, retry bool) {
	project := strings.TrimSpace(os.Getenv("AO_PROJECT_ID"))
	if project == "" {
		return "", false
	}
	target, isSend := queuedSendTarget(c.deps, args)
	if !isSend {
		return "", false
	}
	if target == "" {
		return "name the target session by its id", false
	}
	deps, requests := trackDaemonRequests(c.deps)
	var res sessionResponse
	if err := (&commandContext{deps: deps}).getJSON(ctx, "sessions/"+url.PathEscape(target), &res); err != nil {
		var responseErr apiResponseError
		switch {
		case errors.Is(err, errDaemonUnavailable) && requests.nothingReachedDaemon(err):
			return "", true
		case errors.As(err, &responseErr) && responseErr.StatusCode == http.StatusNotFound:
			return "Orchestrator does not know the target session", false
		}
		return "Orchestrator could not say which project the target session is in", false
	}
	got := res.Session
	switch {
	case got.ID == "" || got.ProjectID == "":
		return "Orchestrator could not say which project the target session is in", false
	case got.ID != target:
		return "Orchestrator answered for another session; name the target session by its id", false
	case got.ProjectID != project:
		return "the target session is in another project; run the ao command directly so agy can ask the person", false
	}
	return "", false
}

// queuedSendTarget reads a queued ao send's --session the way the command does.
func queuedSendTarget(deps Deps, args []string) (target string, isSend bool) {
	deps.Out, deps.Err, deps.In = io.Discard, io.Discard, strings.NewReader("")
	root := NewRootCommand(deps)
	cmd, rest, err := root.Find(args)
	if err != nil || cmd.CommandPath() != "ao send" {
		return "", false
	}
	if cmd.ParseFlags(rest) != nil {
		return "", true
	}
	target, _ = cmd.Flags().GetString("session")
	return strings.TrimSpace(target), true
}

// enterQueuedDir makes the command's folder, relative to the workspace, the
// working directory, and returns how to go back. The folder is opened through
// a root of the workspace, so it cannot lead outside it, and entered by its
// handle, so a rename afterwards cannot redirect it.
func enterQueuedDir(workspace, rel string) (func(), error) {
	if rel == "" {
		rel = "."
	}
	if !filepath.IsLocal(rel) {
		return nil, errors.New("not a relative path inside the workspace")
	}
	previous, err := os.Open(".")
	if err != nil {
		return nil, err
	}
	if err := chdirInside(workspace, rel); err != nil {
		_ = previous.Close()
		return nil, err
	}
	return func() {
		_ = previous.Chdir()
		_ = previous.Close()
	}, nil
}

// chdirInside enters workspace/rel through a root of workspace, by handle.
func chdirInside(workspace, rel string) error {
	root, err := os.OpenRoot(workspace)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	dir, err := root.Open(rel)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Chdir()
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
