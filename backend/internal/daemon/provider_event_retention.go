package daemon

import (
	"context"
	"log/slog"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

const (
	providerEventRetention = 7 * 24 * time.Hour
	providerEventBatchSize = 512
	providerEventBatches   = 8
	providerEventBudget    = 5 * time.Second
	providerEventPageLimit = 256
)

func maintainProviderEventArchive(ctx context.Context, store *sqlite.Store, log *slog.Logger, cursor int64) int64 {
	cutoff := time.Now().Add(-providerEventRetention)
	work, cancel := context.WithTimeout(ctx, providerEventBudget)
	defer cancel()

	var pruned int64
	for range providerEventBatches {
		next, n, err := store.PruneProviderEventPayloads(work, cutoff, cursor, providerEventBatchSize)
		if err != nil {
			if ctx.Err() == nil {
				log.Warn("provider event payload retention failed", "error", err)
			}
			break
		}
		cursor = next
		pruned += n
		if cursor == 0 {
			break
		}
	}
	if pruned > 0 {
		log.Debug("provider events pruned", "rows", pruned)
	}
	if work.Err() != nil {
		return cursor
	}
	free, err := store.FreelistCount(work)
	if err == nil && free >= providerEventPageLimit {
		err = store.IncrementalVacuum(work, providerEventPageLimit)
	}
	if err != nil && ctx.Err() == nil {
		log.Warn("provider event free-page reclaim failed", "error", err)
	}
	return cursor
}
