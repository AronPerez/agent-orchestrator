package sessionmanager

import (
	"path/filepath"

	"github.com/aoagents/agent-orchestrator/backend/internal/a2ui"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/skillassets"
)

const envA2UIChat = config.EnvA2UIChat

func a2uiChatFor(harness domain.AgentHarness) bool {
	return a2ui.Harness(harness)
}

func a2uiGuide(dataDir string) string {
	return filepath.ToSlash(filepath.Join(skillassets.Dir(dataDir), "commands", "a2ui.md"))
}
