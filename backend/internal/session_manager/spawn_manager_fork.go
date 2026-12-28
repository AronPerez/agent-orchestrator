package sessionmanager

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// CheckSpawnManager refuses a named manager for a session that cannot have one.
// It also refuses a starter on another computer as manager: here, its id could
// be some other session. Whether the manager fits is checked in the write that
// stores the session.
func CheckSpawnManager(cfg ports.SpawnConfig) error {
	if cfg.ManagerSessionID == "" {
		return nil
	}
	if reason := domain.ManagedWorkerRefusal(domain.SessionRecord{Kind: cfg.Kind, RequestedOutput: cfg.RequestedOutput}); reason != "" {
		return &domain.ManagerChangeRefusedError{Reason: reason}
	}
	if cfg.ParentHostID != "" && cfg.ManagerSessionID == cfg.ParentSessionID {
		return &domain.ManagerChangeRefusedError{Reason: domain.ManagerRefusedElsewhere, Session: cfg.ManagerSessionID}
	}
	return nil
}

// storedManager is the manager to store for a new session: none when it is the
// session that starts it, which is its manager anyway.
func storedManager(cfg ports.SpawnConfig) domain.SessionID {
	if cfg.ManagerSessionID == cfg.ParentSessionID {
		return ""
	}
	return cfg.ManagerSessionID
}

type spawnManagerKey struct{}

// withStartingManager gives rec the manager it is being started for. A prepared
// task's row gets it only when it is promoted, after its instructions are built.
func withStartingManager(ctx context.Context, rec domain.SessionRecord) domain.SessionRecord {
	if id, _ := ctx.Value(spawnManagerKey{}).(domain.SessionID); id != "" {
		rec.ManagerSessionID = id
	}
	return rec
}
