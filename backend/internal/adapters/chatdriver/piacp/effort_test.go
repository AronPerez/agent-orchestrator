package piacp

import (
	"context"
	"log/slog"
	"os"
	"testing"

	acpdriver "github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/acp"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/acp/acptest"
)

var fakeAgent = acptest.Agent{
	EffortID: "thought_level", NoEffortCode: -32602,
	Name: distributionName, Version: minimumVersion,
}

func TestMain(m *testing.M) { acptest.Main(m, fakeAgent) }

func TestRefusedSavedEffortDoesNotStopMessages(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", t.TempDir())
	log := slog.New(slog.DiscardHandler)
	resolve := func(context.Context) (string, error) { return os.Executable() }
	acptest.RequireRefusedEffortSkipped(t, acpdriver.New(buildConfig(acptest.Plugin{}, resolve, log), log), fakeAgent)
}
