package ompacp

import (
	"context"
	"log/slog"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/acp/acptest"
)

// OMP takes a level it knows on any model, moving it to one the model has, and
// answers a word it does not know with an internal error. Read in OMP 19.8.12's
// source, not run.
var fakeAgent = acptest.Agent{EffortID: "thinking", UnknownLevelDetails: "Unknown ACP thinking level: "}

func TestMain(m *testing.M) { acptest.Main(m, fakeAgent) }

func TestUnknownSavedEffortDoesNotStopMessages(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	supported := func(context.Context, string) error { return nil }
	driver := newDriver(acptest.Plugin{}, supported, slog.New(slog.DiscardHandler))
	acptest.RequireSavedEffort(t, driver, fakeAgent, "turbo", "low")
	acptest.RequireRefusedEffortSkipped(t, driver, fakeAgent)
}
