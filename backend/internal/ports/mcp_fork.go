package ports

import "github.com/aoagents/agent-orchestrator/backend/internal/errors"

// ErrChatMCPServerNotFound means the live provider no longer has the requested server.
var ErrChatMCPServerNotFound = errors.New("chat tool server not found")
