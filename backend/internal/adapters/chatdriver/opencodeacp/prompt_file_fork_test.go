package opencodeacp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	acpdriver "github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/acp"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// Linux refuses a single environment string over this many bytes.
const linuxMaxEnvString = 128 * 1024

func TestLongStandingInstructionsAreReferencedByFile(t *testing.T) {
	prompt := strings.Repeat("Keep the fork's rules. {env:HOME} <literal>\n", 1000)
	dataDir := t.TempDir()
	// A side chat's file belongs to its session, whose prompts are removed with it.
	_, env, err := configure(context.Background(), acpdriver.LaunchConfig{
		SessionID: "side-host-9", SkillSessionID: "worker-1", DataDir: dataDir, SystemPrompt: prompt, Permissions: ports.PermissionModeDefault,
	})
	if err != nil {
		t.Fatal(err)
	}
	content := env["OPENCODE_CONFIG_CONTENT"]
	if len("OPENCODE_CONFIG_CONTENT=")+len(content) >= linuxMaxEnvString {
		t.Fatalf("config is %d bytes, over Linux's limit", len(content))
	}
	var config struct {
		Agent map[string]struct {
			Prompt string `json:"prompt"`
		} `json:"agent"`
	}
	if err := json.Unmarshal([]byte(content), &config); err != nil {
		t.Fatal(err)
	}
	if len(config.Agent) != 4 {
		t.Fatalf("agents = %d, want one per approval tier", len(config.Agent))
	}
	for name, agent := range config.Agent {
		path, ok := strings.CutPrefix(agent.Prompt, "{file:")
		if !ok || !strings.HasSuffix(path, "}") {
			t.Fatalf("%s prompt = %.60q, want a file reference", name, agent.Prompt)
		}
		path = strings.TrimSuffix(path, "}")
		if filepath.Dir(path) != filepath.Join(dataDir, "prompts", "worker-1") {
			t.Fatalf("%s prompt file is at %s, want the owning session's prompt directory", name, path)
		}
		written, err := os.ReadFile(path)
		if err != nil || string(written) != prompt {
			t.Fatalf("%s prompt file = %d bytes, %v; want the prompt verbatim", name, len(written), err)
		}
	}
}

func TestShortStandingInstructionsStayInline(t *testing.T) {
	dataDir := t.TempDir()
	_, env, err := configure(context.Background(), acpdriver.LaunchConfig{
		SessionID: "background-1", DataDir: dataDir, SystemPrompt: "Name this task.", Permissions: ports.PermissionModeDefault,
	})
	if err != nil {
		t.Fatal(err)
	}
	if content := env["OPENCODE_CONFIG_CONTENT"]; !strings.Contains(content, "Name this task.") || strings.Contains(content, "{file:") {
		t.Fatalf("config = %s, want the prompt inline", content)
	}
	if entries, _ := os.ReadDir(dataDir); len(entries) != 0 {
		t.Fatalf("a short prompt wrote %d entries under the data directory", len(entries))
	}
}
