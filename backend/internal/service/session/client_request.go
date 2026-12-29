package session

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// FindByClientRequest returns the session a clientRequestId started. False says
// none is recorded: a start still being checked is not visible yet, and a
// deleted session took its request id with it.
func (s *Service) FindByClientRequest(ctx context.Context, id string) (domain.Session, bool, error) {
	rec, found, err := s.store.GetSessionByClientRequestID(ctx, id)
	if err != nil || !found || rec.IsTaskPreparation {
		return domain.Session{}, false, err
	}
	session, err := s.Get(ctx, rec.ID)
	var refused *apierr.Error
	if errors.As(err, &refused) && refused.Kind == apierr.KindNotFound {
		// Deleted between the two reads.
		return domain.Session{}, false, nil
	}
	return session, err == nil, err
}
