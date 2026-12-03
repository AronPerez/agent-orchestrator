package daemon

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestProviderLimitsFindAnAgyInstalledAfterTheFirstRead(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("agy's quota is not read on Windows")
	}
	writeAgy := func(dir, version string) {
		script := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo " + version + "; exit 0; fi\n" +
			`echo '{"status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{}}}'` + "\n"
		if err := os.WriteFile(filepath.Join(dir, "agy"), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	oldDir, newDir := t.TempDir(), t.TempDir()
	path := func(dirs ...string) {
		list := append(dirs, "/usr/bin", "/bin")
		t.Setenv("PATH", strings.Join(list, string(os.PathListSeparator)))
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AGY_ADC_AUTH", "")
	writeAgy(oldDir, "1.0.0")
	path(oldDir)
	reader := newProviderLimits(config.Config{DataDir: t.TempDir()})
	if got := reader.Limits(context.Background(), false)[0]; got.State != domain.ProviderLimitsUpdateRequired {
		t.Fatalf("old agy: %+v", got)
	}

	writeAgy(newDir, "1.5.22")
	path(newDir, oldDir)

	if got := reader.Limits(context.Background(), true)[0]; got.State != domain.ProviderLimitsOK {
		t.Fatalf("after installing a newer agy: %+v", got)
	}
}
