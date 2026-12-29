package daemon

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/hookutil"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

const (
	providerEventRetention = 7 * 24 * time.Hour
	providerEventBatchSize = 512
	providerEventBatches   = 8
	providerEventBudget    = 5 * time.Second
	providerEventPageLimit = 256
)

func maintainProviderEventArchive(ctx context.Context, store *sqlite.Store, log *slog.Logger, dataDir string) {
	cursorPath := filepath.Join(dataDir, "provider-event-retention.cursor")
	cursor, err := readProviderEventCursor(cursorPath)
	if err != nil {
		log.Warn("read provider event retention cursor failed; restarting scan", "error", err)
	}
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
		pruned += n
		if next != cursor {
			if err := hookutil.AtomicWriteFile(cursorPath, strconv.AppendInt(nil, next, 10), 0o600); err != nil {
				log.Warn("save provider event retention cursor failed", "error", err)
				break
			}
			cursor = next
		}
		if cursor == 0 {
			break
		}
	}
	if pruned > 0 {
		log.Debug("provider events pruned", "rows", pruned)
	}
	if work.Err() != nil {
		return
	}
	free, err := store.FreelistCount(work)
	if err == nil && free >= providerEventPageLimit {
		err = store.IncrementalVacuum(work, providerEventPageLimit)
	}
	if err != nil && ctx.Err() == nil {
		log.Warn("provider event free-page reclaim failed", "error", err)
	}
}

func readProviderEventCursor(path string) (int64, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	cursor, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil || cursor < 0 {
		return 0, errors.New("invalid provider event retention cursor")
	}
	return cursor, nil
}
