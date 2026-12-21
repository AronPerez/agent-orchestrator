package report

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

func (s *Service) checkWaitingOn(ctx context.Context, worker domain.SessionRecord, input CreateInput) error {
	refuse := func(message string) error { return apierr.Invalid("REPORT_WAITING_ON_INVALID", message, nil) }
	switch {
	case input.WaitingOnSessionID == "":
		return nil
	case input.State != domain.ReportWaiting:
		return refuse("--on goes only with --waiting")
	case input.WaitingOnSessionID == worker.ID:
		return refuse("A session can't wait for itself")
	}
	awaited, found, err := s.store.GetSession(ctx, input.WaitingOnSessionID)
	switch {
	case err != nil:
		return err
	case !found:
		return apierr.NotFound("SESSION_NOT_FOUND", "Unknown session")
	case awaited.ProjectID != worker.ProjectID:
		return refuse("That session is in another project")
	case awaited.IsTerminated:
		return refuse("That session has ended")
	}
	return nil
}
