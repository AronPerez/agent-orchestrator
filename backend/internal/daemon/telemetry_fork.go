package daemon

import (
	"log/slog"
	"strings"

	telemetryadapter "github.com/aoagents/agent-orchestrator/backend/internal/adapters/telemetry"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
)

// applyForkTelemetry is the fork's telemetry policy, applied before any sink is
// built: opted out until the user chooses, and no exporter without a key (so
// nothing is queued, warned about or looked up for it).
func applyForkTelemetry(cfg *config.Config, log *slog.Logger) {
	if strings.TrimSpace(cfg.Telemetry.PostHogKey) == "" {
		cfg.Telemetry.Remote = config.TelemetryRemoteOff
	}
	if err := telemetryadapter.ApplyForkDefault(cfg.DataDir); err != nil {
		log.Warn("telemetry stays off: could not record the opted-out default", "error", err)
		cfg.Telemetry.Remote = config.TelemetryRemoteOff
		cfg.Telemetry.SentryDSN = ""
	}
}
