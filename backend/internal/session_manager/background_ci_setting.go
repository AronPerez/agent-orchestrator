package sessionmanager

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
)

// envBackgroundCI on a chat session's `ao mcp` server makes it offer pr_subscribe.
const envBackgroundCI = config.EnvBackgroundCI

const envQuickReplies = config.EnvQuickReplies

// SetBackgroundCIEnabled supplies the Background CI setting. While it reports
// true, new sessions are told about PR event watches and chat tool servers
// offer pr_subscribe; sessions already running keep what they started with.
func (m *Manager) SetBackgroundCIEnabled(enabled func(context.Context) bool) {
	m.backgroundCIMu.Lock()
	defer m.backgroundCIMu.Unlock()
	m.backgroundCI = enabled
}

func (m *Manager) backgroundCIEnabled(ctx context.Context) bool {
	m.backgroundCIMu.Lock()
	enabled := m.backgroundCI
	m.backgroundCIMu.Unlock()
	return enabled != nil && enabled(ctx)
}
