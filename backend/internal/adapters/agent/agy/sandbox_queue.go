package agy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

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
)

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
	// .agents/.gitignore already ignores the whole folder; this keeps the
	// marker ignored even where a project tracks .agents/.gitignore itself.
	return hookutil.EnsureWorkspaceGitignore(dir, SandboxQueueMarker)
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
