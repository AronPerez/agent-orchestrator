package review

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// WakeReviewer starts an idle-stopped reviewer again for a person's message.
func (s *Service) WakeReviewer(ctx context.Context, review domain.Review) error {
	release, err := s.acquireReviewerCodexAdmission(ctx, review.SessionID, review.Harness)
	if err != nil {
		return err
	}
	defer release()
	return s.engine.WakeReviewer(ctx, review)
}
