package sessionmanager

import (
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/claudecode"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/opencodev2"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func TestAcceptsSemantic(t *testing.T) {
	for name, tc := range map[string]struct {
		agent  ports.Agent
		mode   domain.SessionMode
		launch string
		want   bool
	}{
		"a running terminal that confirms": {claudecode.New(), domain.SessionModeTUI, "launch", true},
		"a terminal that is starting":      {claudecode.New(), domain.SessionModeTUI, "", false},
		"a terminal that cannot confirm":   {opencodev2.New(), domain.SessionModeTUI, "launch", false},
		"a chat that is starting":          {opencodev2.New(), domain.SessionModeChat, "", true},
	} {
		rec := domain.SessionRecord{Mode: tc.mode, Metadata: domain.SessionMetadata{RuntimeLaunchID: tc.launch}}
		if got := New(Deps{Agents: singleAgent{agent: tc.agent}}).AcceptsSemantic(rec); got != tc.want {
			t.Errorf("%s: accepts = %v, want %v", name, got, tc.want)
		}
	}
}
