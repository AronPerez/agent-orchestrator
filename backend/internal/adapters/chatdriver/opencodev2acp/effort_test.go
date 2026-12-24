package opencodev2acp

import (
	"log/slog"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/acp/acptest"
)

// OpenCode 2 answers invalid params to a level the model lacks, and to any level
// for a model without levels.
var fakeAgent = acptest.Agent{EffortID: "effort", NoEffortCode: -32602}

// TestMain also makes the test binary the chat host every test here starts.
func TestMain(m *testing.M) { acptest.Main(m, fakeAgent) }

func TestRefusedSavedEffortDoesNotStopMessages(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	acptest.RequireRefusedEffortSkipped(t, New(acptest.Plugin{}, slog.New(slog.DiscardHandler)), fakeAgent)
}
