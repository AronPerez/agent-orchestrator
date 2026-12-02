package agy

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func TestHooksInstallTheSandboxQueue(t *testing.T) {
	workspace := t.TempDir()
	if err := New().GetAgentHooks(context.Background(), ports.WorkspaceHookConfig{WorkspacePath: workspace}); err != nil {
		t.Fatal(err)
	}
	queue := filepath.Join(workspace, ".agents", SandboxQueueDirName)
	if info, err := os.Lstat(filepath.Join(queue, SandboxQueueMarker)); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("queue marker: %v, %v", info, err)
	}
	ignore, err := os.ReadFile(filepath.Join(workspace, ".agents", ".gitignore"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(ignore), "/"+SandboxQueueDirName+"\n") || !strings.Contains(string(ignore), "/hooks.json\n") {
		t.Fatalf("queued commands and results must stay out of git: %q", ignore)
	}

	result := filepath.Join(queue, "results", "1.txt")
	if err := os.MkdirAll(filepath.Dir(result), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(result, []byte("exit: 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := New().UninstallHooks(context.Background(), workspace); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(queue, SandboxQueueMarker)); !os.IsNotExist(err) {
		t.Fatalf("uninstall must stop queuing: %v", err)
	}
	if _, err := os.Stat(result); err != nil {
		t.Fatalf("uninstall must keep results for the person: %v", err)
	}
}

func TestHooksRefuseASymlinkedSandboxQueue(t *testing.T) {
	workspace, elsewhere := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(workspace, ".agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(workspace, ".agents", SandboxQueueDirName)); err != nil {
		t.Fatal(err)
	}
	if err := New().GetAgentHooks(context.Background(), ports.WorkspaceHookConfig{WorkspacePath: workspace}); err == nil {
		t.Fatal("a symlinked queue folder must be refused")
	}
	if entries, _ := os.ReadDir(elsewhere); len(entries) != 0 {
		t.Fatalf("wrote through the symlink: %v", entries)
	}
}
