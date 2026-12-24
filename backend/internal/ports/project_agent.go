package ports

import "github.com/aoagents/agent-orchestrator/backend/internal/domain"

// ProjectAgent is the agent a project's orchestrator runs on, or would start on.
type ProjectAgent struct {
	ProjectID domain.ProjectID
	// SessionID is the running orchestrator, empty when none runs.
	SessionID domain.SessionID
	Harness   domain.AgentHarness
	Model     string
	// OwnSettings is set when the project has agent settings of its own.
	OwnSettings bool
}
