package sessionmanager

import (
	"context"
	"path/filepath"

	"github.com/aoagents/agent-orchestrator/backend/internal/a2ui"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// envA2UIChat on a chat session's `ao mcp` server makes it offer a2ui_render.
const envA2UIChat = config.EnvA2UIChat

// SetA2UIChatEnabled supplies the A2UI chat surfaces beta. While it reports
// true, new Claude Code and Codex chats get the a2ui_render tool and a pointer
// to its guide; sessions already running keep what they started with.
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

// a2uiPromptFor returns the standing pointer for a chat session that gets the
// tool, and nothing otherwise. It stays one short paragraph: the catalog guide
// (about 2k tokens) is read on demand from the skill's commands/a2ui.md, so a
// session that never draws a surface does not carry it.
func (m *Manager) a2uiPromptFor(ctx context.Context, sessionID domain.SessionID, skillDir string) string {
	rec, ok, err := m.store.GetSession(ctx, sessionID)
	if err != nil || !ok || !m.a2uiChatFor(ctx, rec.Harness) {
		return ""
	}
	return a2uiPrompt(skillDir)
}

func a2uiPrompt(skillDir string) string {
	guide := filepath.ToSlash(filepath.Join(skillDir, "commands", "a2ui.md"))
	return "## A2UI chat surfaces (beta)\n\n" +
		"The `a2ui_render` tool from Orchestrator's `ao` tool server shows a small native, read-only surface in this thread: a table, a status list, or typed links to sessions, pull requests, artifacts, decisions, files and branches. " +
		"Use it when rows of peer items or statuses read better than prose; use `html_render` for charts and mockups. " +
		"Before your first `a2ui_render` call in this session, read `" + guide + "`: it lists the catalog and its rules. " +
		"Surfaces cannot act: there are no buttons or inputs, so ask questions in your reply text."
}
