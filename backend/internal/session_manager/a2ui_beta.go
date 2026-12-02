package sessionmanager

import (
	"context"
	"path/filepath"

	"github.com/aoagents/agent-orchestrator/backend/internal/a2ui"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/skillassets"
)

// envA2UIChat on a chat session's `ao mcp` server holds the A2UI guide's path
// and makes the server offer a2ui_render.
const envA2UIChat = config.EnvA2UIChat

// SetA2UIChatEnabled supplies the A2UI chat surfaces beta. While it reports
// true, new Claude Code and Codex chats get the a2ui_render tool; sessions
// already running keep what they started with.
func (m *Manager) SetA2UIChatEnabled(enabled func(context.Context) bool) {
	m.a2uiChatMu.Lock()
	defer m.a2uiChatMu.Unlock()
	m.a2uiChat = enabled
}

// a2uiChatFor reports whether a new chat of harness gets the A2UI tool.
func (m *Manager) a2uiChatFor(ctx context.Context, harness domain.AgentHarness) bool {
	if !a2ui.Harness(harness) {
		return false
	}
	m.a2uiChatMu.Lock()
	enabled := m.a2uiChat
	m.a2uiChatMu.Unlock()
	return enabled != nil && enabled(ctx)
}

// a2uiGuide is the on-demand catalog guide (about 1.5k tokens). The tool's
// description names it, so the tool and the pointer to its guide come from
// one decision, and a chat that never draws a surface carries neither the
// guide nor a standing prompt section.
func a2uiGuide(dataDir string) string {
	return filepath.ToSlash(filepath.Join(skillassets.Dir(dataDir), "commands", "a2ui.md"))
}
