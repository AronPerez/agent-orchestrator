package opencodeacp

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/opencode"
	acpdriver "github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/acp"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// maxInlineConfigBytes keeps OPENCODE_CONFIG_CONTENT well under the 128 KiB
// Linux allows one environment string. Past it the launch fails with
// "argument list too long".
const maxInlineConfigBytes = 64 * 1024

// withinEnvLimit returns OpenCode's inline config, small enough to launch with.
// The config carries the standing instructions once per approval tier, so long
// instructions move to a file the config names with OpenCode's {file:} reference.
func withinEnvLimit(cfg acpdriver.LaunchConfig, content string) (string, error) {
	if len(content) <= maxInlineConfigBytes {
		return content, nil
	}
	reference, err := promptReference(cfg)
	if err != nil || reference == "" {
		return content, err
	}
	return opencode.PrepareACPConfigContent(cfg.Env["OPENCODE_CONFIG_CONTENT"], reference, cfg.Permissions, cfg.NoFileEdits)
}

// promptReference writes the standing instructions under the owning session's
// prompt directory, which the session manager removes with the session, and
// returns the reference to it. It returns "" when there is nowhere to write or
// the path cannot be carried in a reference.
func promptReference(cfg acpdriver.LaunchConfig) (string, error) {
	owner := string(ports.SkillsOf(cfg.SessionID, cfg.SkillSessionID))
	if !filepath.IsAbs(cfg.DataDir) || owner == "" || owner != filepath.Base(owner) {
		return "", nil
	}
	dir := filepath.Join(cfg.DataDir, "prompts", owner)
	// Named by content, so a side chat never overwrites its session's file.
	path := filepath.Join(dir, fmt.Sprintf("opencode-%.8x.md", sha256.Sum256([]byte(cfg.SystemPrompt))))
	reference := filepath.ToSlash(path)
	// OpenCode reads the reference from the raw JSON text, before unescaping it.
	if strings.ContainsAny(reference, "{}\"\\<>&\n") {
		return "", nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", errors.Errorf("opencode: create prompt directory: %w", err)
	}
	if err := os.WriteFile(path, []byte(cfg.SystemPrompt), 0o600); err != nil {
		return "", errors.Errorf("opencode: write standing instructions: %w", err)
	}
	return "{file:" + reference + "}", nil
}
