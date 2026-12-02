package agy

import (
	"crypto/rand"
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
	// SandboxQueueTokenEnv holds a random token AO gives each agy launch. `ao`
	// writes it into every entry and the hook runs only entries carrying the
	// token of its own launch, so a file that came with the checkout, or that
	// an earlier session left behind, is never run.
	SandboxQueueTokenEnv = "AO_AGY_QUEUE_TOKEN" //nolint:gosec // Environment variable name, not a credential.
)

// AugmentRuntimeEnv gives the launch its sandbox queue token.
func (p *Plugin) AugmentRuntimeEnv(env map[string]string, _ string) {
	if env == nil || env[SandboxQueueTokenEnv] != "" {
		return
	}
	token := make([]byte, 16)
	if _, err := rand.Read(token); err != nil {
		return // no token: nothing is queued for this launch
	}
	env[SandboxQueueTokenEnv] = hex.EncodeToString(token)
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

// legacyLauncherMark identifies the launcher script PR #342 wrote.
const legacyLauncherMark = "agent-orchestrator: agy sandbox launcher"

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

// removeLegacyLaunchers deletes the launcher scripts #342 wrote under the
// data directory. Only files carrying its marker are removed.
func removeLegacyLaunchers(dataDir string) {
	if strings.TrimSpace(dataDir) == "" {
		return
	}
	launcher := filepath.Join(dataDir, "runtime", "agy", "ao")
	if data, err := os.ReadFile(launcher); err == nil && strings.Contains(string(data), legacyLauncherMark) { //nolint:gosec // AO-owned data path
		_ = os.Remove(launcher)
	}
}
