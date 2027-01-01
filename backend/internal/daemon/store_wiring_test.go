package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestOpenStoreRefusesDatabaseMigratedByNewerAO(t *testing.T) {
	cfg := config.Config{DataDir: t.TempDir()}
	sqlitetest.MustCreateNewerSchemaAt(t, cfg.DataDir)

	store, err := openStoreReporting(cfg, slog.New(slog.DiscardHandler), nil, nil, nil)
	if err == nil {
		_ = store.Close()
		t.Fatal("openStore succeeded on a database a newer AO migrated; want a refusal")
	}
	if !errors.Is(err, sqlite.ErrSchemaNewer) {
		t.Fatalf("openStore error = %v, want sqlite.ErrSchemaNewer", err)
	}
	// Run returns this error unchanged and the process prints it to stderr,
	// which the desktop shows under "Show details".
	if !strings.HasPrefix(err.Error(), "open store: ") || !strings.Contains(err.Error(), fmt.Sprintf("migration %d applied", sqlitetest.NewerSchemaVersion)) {
		t.Fatalf("openStore error = %q, want an %q-prefixed message naming the newer migration", err, "open store: ")
	}
}

func TestOpenStoreAllowNewerSchemaOpensAndWarns(t *testing.T) {
	var logs bytes.Buffer
	cfg := config.Config{DataDir: t.TempDir(), AllowNewerSchema: true}
	sqlitetest.MustCreateNewerSchemaAt(t, cfg.DataDir)

	store, err := openStoreReporting(cfg, slog.New(slog.NewTextHandler(&logs, nil)), nil, nil, nil)
	if err != nil {
		t.Fatalf("openStore with AO_ALLOW_NEWER_SCHEMA: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "AO_ALLOW_NEWER_SCHEMA") {
		t.Fatalf("override was not announced with a warning; log:\n%s", logs.String())
	}
}

func TestOpenStoreOpensCurrentDatabaseWithoutWarning(t *testing.T) {
	var logs bytes.Buffer
	cfg := config.Config{DataDir: t.TempDir()}

	store, err := openStoreReporting(cfg, slog.New(slog.NewTextHandler(&logs, nil)), nil, nil, nil)
	if err != nil {
		t.Fatalf("openStore on a fresh data dir: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	if logs.Len() != 0 {
		t.Fatalf("openStore logged without the override set:\n%s", logs.String())
	}
}

func TestUpdateCopyIsTrackedOnlyForACleanBuildStamp(t *testing.T) {
	const release = "55cf1a4c0d1a1f220cdc66af9b6b07e95417522e"
	for _, tc := range []struct {
		name, stamp string
		allowNewer  bool
		tracked     bool
	}{
		{name: "release from an untouched tag", stamp: release, tracked: true},
		{name: "uncommitted changes", stamp: release + "-dirty"},
		{name: "no stamp", stamp: ""},
		{name: "newer schema allowed", stamp: release, allowNewer: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			backups := filepath.Join(dataDir, "backups")
			if err := os.Mkdir(backups, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(backups, ".ao-before-update.json"), []byte(`{"name":"ao-before-update.db"}`), 0o600); err != nil {
				t.Fatal(err)
			}
			startup, err := sqlite.BeginUpdateCopyStartup(dataDir, updateCopyBuild(tc.stamp, tc.allowNewer), "")
			if err != nil {
				t.Fatal(err)
			}
			if got := startup.HasTrackedCopy(); got != tc.tracked {
				t.Fatalf("copy tracked = %t, want %t", got, tc.tracked)
			}
		})
	}
}
