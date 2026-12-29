package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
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

type providerEventCursor struct {
	after int64
	head  int64
}

func maintainProviderEventArchive(ctx context.Context, store *sqlite.Store, log *slog.Logger, dataDir string) {
	cursorPath := filepath.Join(dataDir, "provider-event-retention.cursor")
	cursor, err := readProviderEventCursor(cursorPath)
	if err != nil {
		log.Warn("read provider event retention cursor failed; restarting scan", "error", err)
	}
	cutoff := time.Now().Add(-providerEventRetention)
	work, cancel := context.WithTimeout(ctx, providerEventBudget)
	defer cancel()

	if cursor.head == 0 {
		cursor.head, err = store.ProviderEventRetentionHead(work)
		if err != nil {
			if ctx.Err() == nil {
				log.Warn("read provider event retention head failed", "error", err)
			}
			return
		}
	}
	var pruned int64
	for range providerEventBatches {
		if cursor.head == 0 {
			break
		}
		last, n, err := store.PruneProviderEventPayloads(work, cutoff, cursor.after, cursor.head, providerEventBatchSize)
		if err != nil {
			if ctx.Err() == nil {
				log.Warn("provider event payload retention failed", "error", err)
			}
			break
		}
		pruned += n
		next := providerEventCursor{}
		if last > 0 && last < cursor.head {
			next = providerEventCursor{after: last, head: cursor.head}
		}
		if err := hookutil.AtomicWriteFile(cursorPath, fmt.Appendf(nil, "%d %d", next.after, next.head), 0o600); err != nil {
			log.Warn("save provider event retention cursor failed", "error", err)
			break
		}
		cursor = next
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

func readProviderEventCursor(path string) (providerEventCursor, error) {
	var cursor providerEventCursor
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cursor, nil
	}
	if err != nil {
		return cursor, err
	}
	if _, err := fmt.Sscanf(string(data), "%d %d", &cursor.after, &cursor.head); err != nil ||
		cursor.after < 0 || cursor.head < cursor.after {
		return providerEventCursor{}, errors.New("invalid provider event retention cursor")
	}
	return cursor, nil
}
