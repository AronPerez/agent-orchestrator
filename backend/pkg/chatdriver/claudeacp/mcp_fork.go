package claudeacp

import (
	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func classifyMCPToggleError(err error, server string) error {
	var requestErr *acpsdk.RequestError
	if server != "" && errors.As(err, &requestErr) && requestErr.Code == -32603 {
		if data, ok := requestErr.Data.(map[string]any); ok && data["details"] == "Server not found: "+server {
			return errors.Errorf("%w: %w", ports.ErrChatMCPServerNotFound, err)
		}
	}
	return err
}
