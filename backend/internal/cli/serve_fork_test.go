package cli

import (
	"bytes"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
)

// The first `ao serve` of a fork install exports nothing and does not claim to.
func TestForkServeEnvStartsWithAnalyticsOff(t *testing.T) {
	cfg := setConfigEnv(t)
	t.Setenv("AO_TELEMETRY_POSTHOG_KEY", "test-key")
	c := config.Config{DataDir: t.TempDir(), RunFilePath: cfg.runFile}
	env := forkServeEnv(c, 0)
	if got := envMap(env)["AO_TELEMETRY_REMOTE"]; got != "off" {
		t.Fatalf("AO_TELEMETRY_REMOTE = %q, want off", got)
	}
	var notice bytes.Buffer
	noteAnalyticsOnce(&notice, c, env)
	if notice.Len() != 0 {
		t.Fatalf("notice printed with analytics off: %q", notice.String())
	}
}
