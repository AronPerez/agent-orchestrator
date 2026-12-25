package session

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/sessioncontract"
)

// waitingInV2 reports an Orchestrator V2 worker that is waiting, which is not
// shown as stalled.
func (s *Service) waitingInV2(ctx context.Context, rec domain.SessionRecord) (bool, error) {
	if s.orchestratorMode == nil || s.orchestratorMode(ctx).WithDefault() != domain.OrchestratorModeV2 {
		return false, nil
	}
	latest, _, err := s.store.GetLatestReportBySession(ctx, rec.ID)
	if err != nil {
		return false, errors.Errorf("get latest report for session contract: %w", err)
	}
	return sessioncontract.Waiting(rec, latest, s.now()), nil
}
