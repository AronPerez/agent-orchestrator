package cli

import (
	"os"

	telemetryadapter "github.com/aoagents/agent-orchestrator/backend/internal/adapters/telemetry"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
)

// forkServeEnv is serveEnv under the fork's telemetry policy: opted out until
// the user chooses, and no exporter (or analytics notice) without a key.
func forkServeEnv(cfg config.Config, port int) []string {
	optedOut := telemetryadapter.ApplyForkDefault(cfg.DataDir) != nil || cfg.LocalOnly || telemetryOptedOut(cfg.DataDir)
	env := envMap(serveEnv(os.Environ(), port, optedOut, Version))
	if env["AO_TELEMETRY_POSTHOG_KEY"] == "" {
		env["AO_TELEMETRY_REMOTE"] = "off"
	}
	return envList(env)
}
