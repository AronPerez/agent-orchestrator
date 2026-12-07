package daemon

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	telemetryadapter "github.com/aoagents/agent-orchestrator/backend/internal/adapters/telemetry"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
)

func forkTelemetryConfig(dataDir, key string) config.Config {
	return config.Config{DataDir: dataDir, Telemetry: config.TelemetryConfig{
		Events:      true,
		Remote:      config.TelemetryRemotePostHog,
		PostHogKey:  key,
		PostHogHost: config.DefaultTelemetryPostHogHost,
		SentryDSN:   "https://public@example.test/1",
	}}
}

// The desktop app asks for the PostHog exporter even when the build has no key.
func TestApplyForkTelemetryDropsTheExporterWithoutAKey(t *testing.T) {
	cfg := forkTelemetryConfig(t.TempDir(), "  ")
	applyForkTelemetry(&cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if cfg.Telemetry.Remote != config.TelemetryRemoteOff {
		t.Fatalf("remote = %q, want off", cfg.Telemetry.Remote)
	}
	if _, err := os.Stat(filepath.Join(cfg.DataDir, telemetryadapter.OptOutFile)); err != nil {
		t.Fatalf("install that never chose is not opted out: %v", err)
	}
}

func TestApplyForkTelemetryKeepsASuppliedKey(t *testing.T) {
	cfg := forkTelemetryConfig(t.TempDir(), "test-key")
	applyForkTelemetry(&cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if cfg.Telemetry.Remote != config.TelemetryRemotePostHog || cfg.Telemetry.SentryDSN == "" {
		t.Fatalf("telemetry = %+v, want the supplied key and DSN kept", cfg.Telemetry)
	}
}

func TestApplyForkTelemetryFailsClosed(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := forkTelemetryConfig(notADir, "test-key")
	applyForkTelemetry(&cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if cfg.Telemetry.Remote != config.TelemetryRemoteOff || cfg.Telemetry.SentryDSN != "" {
		t.Fatalf("telemetry = %+v, want nothing exported when the default cannot be recorded", cfg.Telemetry)
	}
}
