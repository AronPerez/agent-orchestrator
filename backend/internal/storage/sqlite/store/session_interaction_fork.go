package store

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/gen"
)

// managerDirects reports an Orchestrator V2 manager messaging a worker it
// started, which counts as new direction like the orchestrator's message.
func managerDirects(ctx context.Context, q *gen.Queries, source, target gen.GetSessionRow) (bool, error) {
	if source.IsTerminated || target.Kind != domain.KindWorker ||
		target.ParentSessionID != string(source.ID) || target.ParentHostID != "" {
		return false, nil
	}
	settings, err := q.GetAppSettings(ctx)
	if err != nil {
		return false, err
	}
	return domain.OrchestratorMode(settings.OrchestratorMode).WithDefault() == domain.OrchestratorModeV2, nil
}
