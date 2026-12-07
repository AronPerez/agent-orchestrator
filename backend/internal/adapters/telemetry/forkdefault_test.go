package telemetry

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/telemetry/policyauthority"
)

func readPolicy(t *testing.T, dir string) policyauthority.Snapshot {
	t.Helper()
	snapshot, err := policyauthority.New(filepath.Join(dir, policyauthority.FileName)).Read(context.Background())
	if err != nil {
		t.Fatalf("read policy: %v", err)
	}
	return snapshot
}

func optedOut(t *testing.T, dir string) bool {
	t.Helper()
	ident, err := NewIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	return ident.OptedOut()
}

// A new install and one that never chose hold the same thing: no marker, and
// either no policy file or the "enabled" one the app used to write by itself.
func TestApplyForkDefaultOptsOutAnInstallThatNeverChose(t *testing.T) {
	autoWritten := `{"schema_version":1,"events_enabled":true,"consent_generation":"11111111-1111-4111-8111-111111111111","updated_at":"2026-01-02T03:04:05.000Z"}`
	for name, policy := range map[string]string{"new install": "", "existing install": autoWritten} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "data")
			if policy != "" {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, policyauthority.FileName), []byte(policy), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := ApplyForkDefault(dir); err != nil {
				t.Fatal(err)
			}
			if got := readPolicy(t, dir); !got.Present || got.EventsEnabled {
				t.Fatalf("error events policy = %+v, want present and disabled", got)
			}
			if !optedOut(t, dir) {
				t.Fatal("usage analytics are not opted out")
			}
		})
	}
}

// Turning the switches on after the default was applied is a choice: a later
// start leaves it alone.
func TestApplyForkDefaultKeepsALaterOptIn(t *testing.T) {
	dir := t.TempDir()
	if err := ApplyForkDefault(dir); err != nil {
		t.Fatal(err)
	}
	enabled := `{"schema_version":1,"events_enabled":true,"consent_generation":"22222222-2222-4222-8222-222222222222","updated_at":"2026-01-02T03:04:05.000Z"}`
	if err := os.WriteFile(filepath.Join(dir, policyauthority.FileName), []byte(enabled), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, OptOutFile)); err != nil {
		t.Fatal(err)
	}
	if err := ApplyForkDefault(dir); err != nil {
		t.Fatal(err)
	}
	if !readPolicy(t, dir).EventsEnabled || optedOut(t, dir) {
		t.Fatal("a later opt-in was reset")
	}
}

func TestApplyForkDefaultReportsAnUnusableDataDir(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ApplyForkDefault(notADir); err == nil {
		t.Fatal("want an error so callers can fail closed")
	}
}
