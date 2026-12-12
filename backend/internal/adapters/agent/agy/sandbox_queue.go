package agy

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/hookutil"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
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
	// SandboxQueueTokenEnv holds the token AO gives each agy Terminal
	// session. `ao` writes it into every entry and the hook runs only entries
	// carrying its session's token. It is derived from the session id and a
	// key under AO's data directory, so it survives a relaunch of the same
	// session, while a file that came with the checkout, or that another
	// session left behind, never matches. The hook checks its own token
	// against the key too, so a launch AO did not give this token (agy Chat,
	// or a host started by an older AO) never delivers.
	SandboxQueueTokenEnv = "AO_AGY_QUEUE_TOKEN" //nolint:gosec // Environment variable name, not a credential.
	// SandboxQueueTokenPrefix starts every token this AO issues. Older AOs
	// issued unprefixed tokens, Chat launches included; those launches keep
	// agy's approval prompt rather than queuing what nothing would deliver.
	SandboxQueueTokenPrefix = "v2."
)

// AugmentRuntimeEnv gives the launch its session's sandbox queue token, or
// none when AO's key or the session id is unavailable, in which case nothing
// is queued. agy Chat's driver clears it again.
func (p *Plugin) AugmentRuntimeEnv(env map[string]string, dataDir string) {
	if env == nil {
		return
	}
	env[SandboxQueueTokenEnv] = ""
	if key, err := sandboxQueueKey(dataDir); err == nil {
		env[SandboxQueueTokenEnv] = sessionQueueToken(key, env["AO_SESSION_ID"])
	}
}

// ValidSessionQueueToken reports whether token is the one AO issues to an agy
// Terminal launch of sessionID. It only reads AO's key, never creates it.
func ValidSessionQueueToken(dataDir, sessionID, token string) bool {
	key, err := readSandboxQueueKey(dataDir)
	if err != nil {
		return false
	}
	want := sessionQueueToken(key, sessionID)
	return want != "" && hmac.Equal([]byte(token), []byte(want))
}

// sessionQueueToken is the prefixed HMAC-SHA256 of the session id under AO's
// queue key, or "" without a session id.
func sessionQueueToken(key []byte, sessionID string) string {
	if strings.TrimSpace(sessionID) == "" {
		return ""
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("agy-sandbox-queue-v2\x00" + sessionID))
	return SandboxQueueTokenPrefix + hex.EncodeToString(mac.Sum(nil))
}

const sandboxQueueKeySize = 32

// sandboxQueueKey returns AO's queue key, creating it once. It lives under
// the data directory, out of the sandboxed worker's reach. A new key is
// written whole to a temporary file and then linked into place, so another
// launch never reads a partial key; linking fails if a key already exists,
// and the launch that lost the race uses that one.
func sandboxQueueKey(dataDir string) ([]byte, error) {
	if key, err := readSandboxQueueKey(dataDir); err == nil {
		return key, nil
	}
	if !filepath.IsAbs(dataDir) {
		return nil, errors.New("no AO data directory")
	}
	path := sandboxQueueKeyPath(dataDir)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	key := make([]byte, sandboxQueueKeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".queue.key-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(key)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	if beforeQueueKeyPublish != nil {
		beforeQueueKeyPublish()
	}
	if err := os.Link(tmp.Name(), path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return readSandboxQueueKey(dataDir) // another launch published first
		}
		return nil, err
	}
	return key, nil
}

// beforeQueueKeyPublish lets a test publish a competing key first.
var beforeQueueKeyPublish func()

func sandboxQueueKeyPath(dataDir string) string {
	return filepath.Join(dataDir, "runtime", "agy", "queue.key")
}

// readSandboxQueueKey reads AO's existing queue key.
func readSandboxQueueKey(dataDir string) ([]byte, error) {
	if !filepath.IsAbs(dataDir) {
		return nil, errors.New("no AO data directory")
	}
	key, err := os.ReadFile(sandboxQueueKeyPath(dataDir)) //nolint:gosec // AO-owned data path
	if err != nil {
		return nil, err
	}
	if len(key) != sandboxQueueKeySize {
		return nil, errors.New("sandbox queue key is unreadable")
	}
	return key, nil
}

const sandboxQueueMarkerText = "Orchestrator: agy sandbox queue.\n" +
	"An ao command that cannot reach Orchestrator from agy's sandbox waits here;\n" +
	"Orchestrator's agy hook runs it as this session after the step ends and\n" +
	"writes its output to results/.\n"

// installSandboxQueue creates the workspace's queue folder and its marker.
func installSandboxQueue(workspacePath string) error {
	dir := filepath.Join(workspacePath, agyHooksDirName, SandboxQueueDirName)
	if info, err := os.Lstat(dir); err == nil && !info.IsDir() {
		return errors.Errorf("refusing to use %s: not a folder", dir)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return errors.Errorf("create %s: %w", dir, err)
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
