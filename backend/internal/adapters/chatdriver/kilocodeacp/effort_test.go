package kilocodeacp

import (
	"log/slog"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/acp/acptest"
)

var fakeAgent = acptest.Agent{EffortID: "effort", NoEffortCode: -32602}

func TestMain(m *testing.M) { acptest.Main(m, fakeAgent) }

func TestRefusedSavedEffortDoesNotStopMessages(t *testing.T) {
	acptest.RequireRefusedEffortSkipped(t, New(acptest.Plugin{}, slog.New(slog.DiscardHandler)), fakeAgent)
}
