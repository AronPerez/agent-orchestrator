package session

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// ClientRequestState is what became of the task a clientRequestId was sent with.
type ClientRequestState string

const (
	// ClientRequestNone says no session is recorded: a start still being checked
	// is not visible yet, and a deleted session took its request id with it.
	ClientRequestNone ClientRequestState = "none"
	// ClientRequestStarting says the launch has not finished: it may still fail.
	ClientRequestStarting ClientRequestState = "starting"
	// ClientRequestFailed says the launch ended without starting the task. Its
	// request id is used up.
	ClientRequestFailed ClientRequestState = "failed"
	// ClientRequestStarted says the session runs, or ran, the task.
	ClientRequestStarted ClientRequestState = "started"
)

// FindByClientRequest tells what became of a clientRequestId, with the session
// once it started.
func (s *Service) FindByClientRequest(ctx context.Context, id string) (domain.Session, ClientRequestState, error) {
	rec, found, err := s.store.GetSessionByClientRequestID(ctx, id)
	switch {
	case err != nil || !found || rec.IsTaskPreparation:
		return domain.Session{}, ClientRequestNone, err
	case !rec.ClientRequestCommitted && rec.IsTerminated:
		return domain.Session{}, ClientRequestFailed, nil
	case !rec.ClientRequestCommitted:
		return domain.Session{}, ClientRequestStarting, nil
	}
	session, err := s.Get(ctx, rec.ID)
	var refused *apierr.Error
	if errors.As(err, &refused) && refused.Kind == apierr.KindNotFound {
		// Deleted between the two reads.
		return domain.Session{}, ClientRequestNone, nil
	}
	return session, ClientRequestStarted, err
}
