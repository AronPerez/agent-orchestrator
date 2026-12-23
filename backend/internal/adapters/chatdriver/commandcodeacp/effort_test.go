package commandcodeacp

import (
	"log/slog"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/acp/acptest"
)

// Command Code 1.100.2 answers method not found for a model without an effort
// setting, and invalid params for a level the model does not offer.
var fakeAgent = acptest.Agent{EffortID: "effort", NoEffortCode: -32601}

func TestMain(m *testing.M) { acptest.Main(m, fakeAgent) }

func TestRefusedSavedEffortDoesNotStopMessages(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	acptest.RequireRefusedEffortSkipped(t, New(acptest.Plugin{}, slog.New(slog.DiscardHandler)), fakeAgent)
}
