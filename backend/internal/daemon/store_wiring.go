package daemon

import (
	"context"
	"log/slog"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/datadirlock"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

// openStore opens the durable store. A database that a newer AO already
// migrated is refused (sqlite.ErrSchemaNewer) so an older build never runs
// against a schema it does not know. AO_ALLOW_NEWER_SCHEMA turns that refusal
// off for developers who switch branches on a shared data dir; the override is
// announced on every start so it cannot stay on unnoticed.
func openStore(cfg config.Config, log *slog.Logger, lock *datadirlock.Lock, update *sqlite.HostUpdateStartup) (*sqlite.Store, error) {
	return openStoreReporting(cfg, log, lock, update, nil)
}

// openStoreReporting is openStore that also reports the progress of the database
// copy made before an update.
func openStoreReporting(cfg config.Config, log *slog.Logger, lock *datadirlock.Lock, update *sqlite.HostUpdateStartup, report func(sqlite.UpdateCopyProgress)) (*sqlite.Store, error) {
	if cfg.AllowNewerSchema {
		log.Warn("AO_ALLOW_NEWER_SCHEMA is set: opening the database even if a newer AO migrated it; this build may misread or corrupt the newer schema")
	}
	store, err := update.OpenStoreReporting(cfg.DataDir, cfg.AllowNewerSchema, lock, report)
	if err != nil {
		return nil, errors.Errorf("open store: %w", err)
	}
	if err := store.SaveProjectDefaultColors(context.Background()); err != nil {
		log.Warn("save orchestrator default colors", "error", err)
	}
	return store, nil
}

func updateCopyBuild(identity string, allowNewerSchema bool) string {
	if allowNewerSchema || strings.HasSuffix(identity, "-dirty") {
		return ""
	}
	return identity
}
