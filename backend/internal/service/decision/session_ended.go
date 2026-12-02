package decision

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// CloseEndedSessions closes every In-progress call raised on this machine
// whose answer was delivered to a session that has since ended without
// recording an outcome, and returns how many it closed. Ended means this
// machine marked the session terminated; an idle session has not ended. The
// close is an outcome written by the system with the session-ended marker, so
// the session, if it is restored, can still record what really happened.
func (s *Service) CloseEndedSessions(ctx context.Context) (int, error) {
	calls, err := s.store.ListDecisionCallsByState(ctx, domain.DecisionStateInProgress, -1)
	if err != nil {
		return 0, err
	}
	known := make(map[domain.SessionID]bool)
	sessionEnded := func(id domain.SessionID) (bool, error) {
		if ended, ok := known[id]; ok {
			return ended, nil
		}
		session, found, err := s.store.GetSession(ctx, id)
		if err != nil {
			return false, err
		}
		known[id] = found && session.IsTerminated
		return known[id], nil
	}
	closed := 0
	var errs []error
	for _, call := range calls {
		if !s.awaitsOutcomeFromSession(call) {
			continue
		}
		ended, err := sessionEnded(call.DeliveredTo)
		if err == nil && ended {
			var done bool
			if done, err = s.closeForEndedSession(ctx, call.ID, call.DeliveredTo); done {
				closed++
			}
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return closed, errors.Join(errs...)
}

// awaitsOutcomeFromSession reports whether the call's standing answer was
// delivered to a session on this machine that has not recorded an outcome.
func (s *Service) awaitsOutcomeFromSession(call domain.DecisionCall) bool {
	return call.Origin == s.hostID && call.State == domain.DecisionStateInProgress &&
		call.Delivery == domain.DecisionDeliverySent && call.DeliveredTo != "" && call.StandingEntryID != ""
}

func (s *Service) closeForEndedSession(ctx context.Context, callID string, session domain.SessionID) (bool, error) {
	call, unlock, err := s.lockedCall(ctx, callID)
	if err != nil {
		return false, err
	}
	defer unlock()
	// A new answer or an outcome may have landed since the list was read.
	if !s.awaitsOutcomeFromSession(call) || call.DeliveredTo != session {
		return false, nil
	}
	_, err = s.write(ctx, domain.DecisionEntry{
		CallID: call.ID, Kind: domain.DecisionKindOutcome, AuthorKind: domain.DecisionAuthorSystem,
	}, domain.DecisionOutcomePayload{
		ForEntry: call.StandingEntryID, Text: domain.DecisionSessionEndedOutcome, Reason: domain.DecisionOutcomeSessionEnded,
	})
	return err == nil, err
}

// EndedSessionSweeper runs CloseEndedSessions once when it starts, which also
// closes calls left from before this version, and again whenever it is woken
// because a session ended. A failed pass is retried after a delay.
type EndedSessionSweeper struct {
	service    *Service
	log        *slog.Logger
	retryDelay time.Duration
	wake       chan struct{}
}

// NewEndedSessionSweeper constructs an idle sweeper for service.
func NewEndedSessionSweeper(service *Service, log *slog.Logger) *EndedSessionSweeper {
	if log == nil {
		log = slog.Default()
	}
	return &EndedSessionSweeper{service: service, log: log, retryDelay: 30 * time.Second, wake: make(chan struct{}, 1)}
}

// Wake asks for another pass. It never blocks.
func (w *EndedSessionSweeper) Wake() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Start runs passes until ctx is cancelled and returns its completion signal.
func (w *EndedSessionSweeper) Start(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			var retry <-chan time.Time
			if !w.pass(ctx) {
				retry = time.After(w.retryDelay)
			}
			select {
			case <-ctx.Done():
				return
			case <-w.wake:
			case <-retry:
			}
		}
	}()
	return done
}

// pass runs one sweep and reports whether it finished without an error.
func (w *EndedSessionSweeper) pass(ctx context.Context) bool {
	closed, err := w.service.CloseEndedSessions(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.log.Warn("closing decisions whose session ended failed", "closed", closed, "err", err)
		}
		return false
	}
	if closed > 0 {
		w.log.Info("closed decisions whose session ended", "closed", closed)
	}
	return true
}
