package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/hookutil"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

const (
	providerEventRetention = 7 * 24 * time.Hour
	providerEventPassEvery = 24 * time.Hour
	providerEventBudget    = 5 * time.Second
	providerEventBatchSize = 128
	providerEventPageLimit = 64
)

type providerEventCursor struct {
	after int64
	head  int64
}

func maintainProviderEventArchive(ctx context.Context, store *sqlite.Store, log *slog.Logger, dataDir string) {
	runProviderEventRetention(ctx, store, log, dataDir, providerEventBudget)
}

func runProviderEventRetention(ctx context.Context, store *sqlite.Store, log *slog.Logger, dataDir string, budget time.Duration) {
	until := time.Now().Add(budget)
	cursorPath := filepath.Join(dataDir, "provider-event-retention.cursor")
	cursor, err := readProviderEventCursor(cursorPath)
	if err != nil {
		log.Warn("read provider event retention cursor failed; restarting scan", "error", err)
	}
	if cursor.head == 0 && (err != nil || providerEventPassDue(cursorPath)) {
		cursor.head, err = store.ProviderEventRetentionHead(ctx)
		if err != nil {
			if ctx.Err() == nil {
				log.Warn("read provider event retention head failed", "error", err)
			}
			return
		}
	}
	pruned, err := pruneProviderEvents(ctx, store, cursorPath, cursor, until)
	if err != nil && ctx.Err() == nil {
		log.Warn("provider event payload retention failed", "error", err)
	}
	if pruned > 0 {
		log.Debug("provider events pruned", "rows", pruned)
	}
	if err := reclaimFreePages(ctx, store, until); err != nil && ctx.Err() == nil {
		log.Warn("provider event free-page reclaim failed", "error", err)
	}
}

func providerEventPassDue(cursorPath string) bool {
	info, err := os.Stat(cursorPath)
	if err != nil {
		return true
	}
	age := time.Since(info.ModTime())
	return age < 0 || age >= providerEventPassEvery
}

func pruneProviderEvents(ctx context.Context, store *sqlite.Store, cursorPath string, cursor providerEventCursor, until time.Time) (int64, error) {
	cutoff := time.Now().Add(-providerEventRetention)
	var pruned int64
	for cursor.head != 0 {
		err := stepAndRest(ctx, func(ctx context.Context) error {
			last, n, err := store.PruneProviderEventPayloads(ctx, cutoff, cursor.after, cursor.head, providerEventBatchSize)
			if err != nil {
				return err
			}
			pruned += n
			cursor.after = last
			if last == 0 || last >= cursor.head {
				cursor = providerEventCursor{}
			}
			return nil
		})
		if err != nil {
			return pruned, err
		}
		if err := hookutil.AtomicWriteFileNoSync(cursorPath, fmt.Appendf(nil, "%d %d", cursor.after, cursor.head), 0o600); err != nil {
			return pruned, errors.Errorf("save cursor: %w", err)
		}
		if err := reclaimFreePages(ctx, store, until); err != nil {
			return pruned, err
		}
		if !time.Now().Before(until) {
			break
		}
	}
	return pruned, nil
}

func reclaimFreePages(ctx context.Context, store *sqlite.Store, until time.Time) error {
	previous := int64(math.MaxInt64)
	for done := false; !done && time.Now().Before(until); {
		err := stepAndRest(ctx, func(ctx context.Context) error {
			free, err := store.FreelistCount(ctx)
			if err != nil {
				return err
			}
			if free < providerEventPageLimit || free >= previous {
				done = true
				return nil
			}
			previous = free
			return store.IncrementalVacuum(ctx, providerEventPageLimit)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// stepAndRest waits as long as the step took, so other writers get at least half of the time.
func stepAndRest(ctx context.Context, step func(context.Context) error) error {
	limited, cancel := context.WithTimeout(ctx, providerEventBudget)
	defer cancel()
	started := time.Now()
	if err := step(limited); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Since(started)):
	}
	return nil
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
