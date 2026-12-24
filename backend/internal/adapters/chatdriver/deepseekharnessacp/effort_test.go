package deepseekharnessacp

import (
	"log/slog"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/acp/acptest"
)

// The published adapter builds its levels from each model's own catalog, so the
// fake agent offers one Orchestrator has no mapping for.
var fakeAgent = acptest.Agent{EffortID: "reasoning_effort", NoEffortCode: -32602, Levels: []string{"ultra"}}

func TestMain(m *testing.M) { acptest.Main(m, fakeAgent) }

func TestRefusedSavedEffortDoesNotStopMessages(t *testing.T) {
	t.Setenv("DSH_HOME", t.TempDir())
	acptest.RequireRefusedEffortSkipped(t, New(acptest.Plugin{}, slog.New(slog.DiscardHandler)), fakeAgent)
}

// DeepSeek Harness decides which levels it takes, not Orchestrator.
func TestEffortOutsideTheMappingDoesNotStopMessages(t *testing.T) {
	t.Setenv("DSH_HOME", t.TempDir())
	driver := New(acptest.Plugin{}, slog.New(slog.DiscardHandler))
	t.Run("refused by the agent", func(t *testing.T) {
		acptest.RequireSavedEffort(t, driver, fakeAgent, "turbo", "low")
	})
	t.Run("offered by the agent", func(t *testing.T) {
		acptest.RequireSavedEffort(t, driver, fakeAgent, "ultra", "ultra")
	})
}
