package agy

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/hookutil"
)

// agy runs a worker's shell commands in its terminal sandbox (Auto mode,
// agy's default), which blocks every network connection, the local
// Orchestrator daemon included. So `ao report` and the other coordination
// commands cannot reach Orchestrator from inside it.
//
// An allow rule that runs them outside the sandbox is not safe: agy's rule
// matcher drops VAR= prefixes and misses backticks inside arguments, so such
// a rule let a worker run anything outside the sandbox unasked. Instead, an
// `ao` command that cannot reach Orchestrator from an agy workspace writes its
// arguments to this queue folder, which the sandbox lets it write. AO's agy
// hook, which agy runs outside the sandbox after every step, checks each queued
// command against a short allowlist and runs it as this session (see the cli
// package's sandbox queue). Nothing the worker writes runs outside the
// sandbox.
const (
	// SandboxQueueDirName is the queue folder inside the workspace's .agents
	// folder, next to hooks.json.
	SandboxQueueDirName = "ao-queue"
	// SandboxQueueMarker marks a queue folder AO set up; `ao` queues only into
	// a folder that has it.
	SandboxQueueMarker = ".ao-queue"
	// SandboxQueueTokenEnv holds the token AO gives each agy session. `ao`
	// writes it into every entry and the hook runs only entries carrying its
	// session's token. It is derived from the session id and a key under AO's
	// data directory, so it survives a relaunch of the same session, while a
	// file that came with the checkout, or that another session left behind,
	// never matches.
	SandboxQueueTokenEnv = "AO_AGY_QUEUE_TOKEN" //nolint:gosec // Environment variable name, not a credential.
)

// AugmentRuntimeEnv gives the launch its sandbox queue token: the session's
// own token when AO's key is available, else a random one for this launch.
func (p *Plugin) AugmentRuntimeEnv(env map[string]string, dataDir string) {
	if env == nil || env[SandboxQueueTokenEnv] != "" {
		return
	}
	if token := sessionQueueToken(dataDir, env["AO_SESSION_ID"]); token != "" {
		env[SandboxQueueTokenEnv] = token
		return
	}
	token := make([]byte, 16)
	if _, err := rand.Read(token); err != nil {
		return // no token: nothing is queued for this launch
	}
	env[SandboxQueueTokenEnv] = hex.EncodeToString(token)
}

// sessionQueueToken is HMAC-SHA256 of the session id under AO's queue key, or
// "" when there is no usable key.
func sessionQueueToken(dataDir, sessionID string) string {
	if !filepath.IsAbs(dataDir) || strings.TrimSpace(sessionID) == "" {
		return ""
	}
	key, err := sandboxQueueKey(dataDir)
	if err != nil {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("agy-sandbox-queue\x00" + sessionID))
	return hex.EncodeToString(mac.Sum(nil))
}

const sandboxQueueKeySize = 32

// sandboxQueueKey returns AO's queue key, creating it once. It lives under
// the data directory, out of the sandboxed worker's reach.
func sandboxQueueKey(dataDir string) ([]byte, error) {
	path := filepath.Join(dataDir, "runtime", "agy", "queue.key")
	if key, err := os.ReadFile(path); err == nil && len(key) == sandboxQueueKeySize { //nolint:gosec // AO-owned data path
		return key, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	key := make([]byte, sandboxQueueKeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // AO-owned data path
	if errors.Is(err, os.ErrExist) {
		// Another launch created it first.
		existing, readErr := os.ReadFile(path) //nolint:gosec // AO-owned data path
		if readErr != nil || len(existing) != sandboxQueueKeySize {
			return nil, errors.New("sandbox queue key is unreadable")
		}
		return existing, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := f.Write(key); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return nil, err
	}
	return key, f.Close()
}

const sandboxQueueMarkerText = "Orchestrator: agy sandbox queue.\n" +
	"An ao command that cannot reach Orchestrator from agy's sandbox waits here;\n" +
	"Orchestrator's agy hook runs it as this session after the step ends and\n" +
	"writes its output to results/.\n"

// installSandboxQueue creates the workspace's queue folder and its marker.
func installSandboxQueue(workspacePath string) error {
	dir := filepath.Join(workspacePath, agyHooksDirName, SandboxQueueDirName)
	if info, err := os.Lstat(dir); err == nil && !info.IsDir() {
		return fmt.Errorf("refusing to use %s: not a folder", dir)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	if err := hookutil.AtomicWriteFile(filepath.Join(dir, SandboxQueueMarker), []byte(sandboxQueueMarkerText), 0o600); err != nil {
		return err
	}
	// .agents/.gitignore ignores the whole folder only when AO owns it; the
	// folder's own ignore file keeps the marker, queued entries and results
	// out of git even under a project's own .agents/.gitignore.
	return hookutil.EnsureWorkspaceGitignore(dir, SandboxQueueMarker, "*")
}

// removeSandboxQueueMarker stops `ao` queuing into the workspace. Queued items
// and results are left for the person to inspect.
func removeSandboxQueueMarker(workspacePath string) error {
	err := os.Remove(filepath.Join(workspacePath, agyHooksDirName, SandboxQueueDirName, SandboxQueueMarker))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// legacyNoteStart and legacyNoteEnd bracket the note PR #342 put ahead of
// the standing instructions, pointing workers at a launcher that no longer
// exists.
const (
	legacyNoteStart = "<!-- agent-orchestrator: agy sandbox note -->\n\n"
	legacyNoteEnd   = "\n\n<!-- /agent-orchestrator: agy sandbox note -->\n\n"
)

// RemoveLegacyLauncherNote strips #342's marked launcher note from the
// workspace's managed rule, keeping the standing instructions after it. A
// Terminal launch rewrites the rule anyway; a resumed Chat does not, so its
// driver calls this. Anything else is left alone.
func RemoveLegacyLauncherNote(workspacePath string) error {
	path := agyStandingRulePath(workspacePath)
	data, err := os.ReadFile(path) //nolint:gosec // path built from caller-owned workspace dir
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	content := string(data)
	if !strings.Contains(content, agyStandingRuleMark) {
		return nil
	}
	i := strings.Index(content, legacyNoteStart)
	if i < 0 {
		return nil
	}
	j := strings.Index(content[i:], legacyNoteEnd)
	if j < 0 {
		return nil // not the complete block #342 wrote; leave it alone
	}
	// Remove only the marked block; the instructions after it stay.
	return hookutil.AtomicWriteFile(path, []byte(content[:i]+content[i+j+len(legacyNoteEnd):]), 0o600)
}
