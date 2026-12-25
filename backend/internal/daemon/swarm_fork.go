package daemon

import (
	"context"
	"net/http"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/observe/sentryobs"
	swarmsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/swarm"
)

// swarmReader reads goals and workers through the daemon's own routes, with no
// app request behind them.
type swarmReader struct {
	read     controllers.TaskStatusFunc
	staffing domain.StaffingReader
	root     http.Handler
}

func (s *swarmReader) Goal(ctx context.Context, session domain.SessionID, turn string) (domain.TaskStatus, error) {
	return s.status(ctx, session, turn)
}

func (s *swarmReader) Worker(ctx context.Context, session domain.SessionID) (domain.TaskStatus, error) {
	return s.status(domain.WithWorkerRead(ctx), session, "")
}

func (s *swarmReader) status(ctx context.Context, session domain.SessionID, turn string) (domain.TaskStatus, error) {
	// backend/main.go starts a daemon that has none.
	if s.read == nil {
		return domain.TaskStatus{}, errors.New("this daemon has no task status")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1", http.NoBody)
	if err != nil {
		return domain.TaskStatus{}, err
	}
	// No token, so the backlog is read directly and needs no queue reader. No
	// turnless reader either: the record holds a done goal open itself, over the
	// readings it keeps, and needs to see when the turns said done.
	status, err := s.read(req, s.root, string(session), turn, s.staffing, nil, nil)
	var api interface{ APIError() (int, string, string) }
	if errors.As(err, &api) {
		if _, code, _ := api.APIError(); code == "SESSION_NOT_FOUND" {
			return status, swarmsvc.ErrSessionGone
		}
	}
	return status, err
}

// deleteCopier runs a function just before it permanently deletes a session.
type deleteCopier interface {
	SetBeforeDelete(func(context.Context, domain.SessionID))
}

// startSwarmRecord keeps the swarm records current until ctx ends.
func startSwarmRecord(ctx context.Context, svc *swarmsvc.Service, reader *swarmReader, root http.Handler, sessions deleteCopier) <-chan struct{} {
	reader.root = root
	done := make(chan struct{})
	if reader.read == nil {
		close(done)
		return done
	}
	// Set only now that the copy has routes to read through.
	sessions.SetBeforeDelete(svc.CopyBeforeDelete)
	go func() {
		defer close(done)
		defer sentryobs.RecoverBackground()
		svc.Run(ctx)
	}()
	return done
}
