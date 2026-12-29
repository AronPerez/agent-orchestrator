// Package managerchange lets a person change who a session reports to, and
// tells the sessions concerned.
package managerchange

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

// noticeLifetime is how long a notice is tried before it is dropped.
const noticeLifetime = 24 * time.Hour

// Store keeps managers and the notices of their changes.
type Store interface {
	ChangeSessionManager(ctx context.Context, change domain.ManagerChange) (domain.ManagerChanged, error)
	GetSession(ctx context.Context, id domain.SessionID) (domain.SessionRecord, bool, error)
	ListManagerChangeNotices(ctx context.Context) ([]domain.ManagerChangeNotice, error)
	SetManagerChangeNoticeSending(ctx context.Context, id string, sending bool) (bool, error)
	DeleteManagerChangeNotice(ctx context.Context, id string) error
}

// Deps are what a Service needs.
type Deps struct {
	Store Store
	// Send delivers a notice without interrupting a turn. A chat takes a
	// repeated messageID as the same message.
	Send func(ctx context.Context, id domain.SessionID, text, messageID string) error
	// LedgerOrigin names this computer in the decision ledger.
	LedgerOrigin string
	// Now defaults to time.Now, Logger to slog.Default.
	Now    func() time.Time
	Logger *slog.Logger
}

// Service changes managers and delivers the notices.
type Service struct {
	d Deps
	// delivering keeps two passes from sending the same notice.
	delivering     sync.Mutex
	due            chan struct{}
	questionsMoved func()
}

// New returns a Service.
func New(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Logger == nil {
		d.Logger = slog.Default()
	}
	return &Service{d: d, due: make(chan struct{}, 1)}
}

// OnQuestionsMoved calls moved after a change that moved waiting questions. Set
// it before the first change.
func (s *Service) OnQuestionsMoved(moved func()) { s.questionsMoved = moved }

// Change makes worker report to manager, or as it did when it was started when
// manager is empty.
func (s *Service) Change(ctx context.Context, worker, manager domain.SessionID) (domain.ManagerChanged, error) {
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		return domain.ManagerChanged{}, errors.Errorf("name the notices: %w", err)
	}
	changed, err := s.d.Store.ChangeSessionManager(ctx, domain.ManagerChange{
		Worker: worker, Manager: manager, At: s.d.Now().UTC(), NoticeID: "manager-change:" + hex.EncodeToString(raw),
		LedgerOrigin: s.d.LedgerOrigin,
	})
	if err != nil {
		return domain.ManagerChanged{}, Refusal(err)
	}
	s.wake()
	if changed.MovedQuestions > 0 && s.questionsMoved != nil {
		s.questionsMoved()
	}
	return changed, nil
}

func (s *Service) wake() {
	select {
	case s.due <- struct{}{}:
	default:
	}
}

// Start delivers the notices of each change until ctx ends. The returned
// channel closes when it has stopped.
func (s *Service) Start(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.due:
				if err := s.Deliver(ctx); err != nil {
					s.d.Logger.Warn("manager change notices not delivered; tried again later", "error", err)
				}
			}
		}
	}()
	return done
}

// HealthTick tries again the notices that could not be sent before.
func (s *Service) HealthTick(context.Context, []domain.ProjectRecord, []domain.SessionRecord, time.Time) error {
	s.wake()
	return nil
}

// Deliver sends every waiting notice. One that cannot be sent now waits for the
// next call; one that may have arrived, or that nobody can read, is dropped.
func (s *Service) Deliver(ctx context.Context) error {
	s.delivering.Lock()
	defer s.delivering.Unlock()
	notices, err := s.d.Store.ListManagerChangeNotices(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, notice := range notices {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := s.deliver(ctx, notice); err != nil {
			errs = append(errs, errors.Errorf("notice %s: %w", notice.ID, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Service) deliver(ctx context.Context, notice domain.ManagerChangeNotice) error {
	receiver, found, err := s.d.Store.GetSession(ctx, notice.Receiver)
	if err != nil {
		return err
	}
	// A terminal cannot say whether an interrupted send arrived.
	interrupted := notice.Sending && domain.NormalizeSessionMode(receiver.Mode) != domain.SessionModeChat
	if !found || interrupted || s.d.Now().Sub(notice.CreatedAt) > noticeLifetime {
		return s.d.Store.DeleteManagerChangeNotice(ctx, notice.ID)
	}
	if current, err := s.d.Store.SetManagerChangeNoticeSending(ctx, notice.ID, true); err != nil || !current {
		return err
	}
	err = s.d.Send(ctx, notice.Receiver, notice.Message, notice.ID)
	after := context.WithoutCancel(ctx)
	switch {
	case err == nil, errors.Is(err, sessionmanager.ErrDeliveryUnconfirmed), errors.Is(err, sessionmanager.ErrTerminated),
		errors.Is(err, sessionmanager.ErrAgentExited), errors.Is(err, sessionmanager.ErrNotFound):
		// A session that is not running reads its manager in its next instructions.
		return s.d.Store.DeleteManagerChangeNotice(after, notice.ID)
	default:
		_, resetErr := s.d.Store.SetManagerChangeNoticeSending(after, notice.ID, false)
		return errors.Join(err, resetErr)
	}
}

// Refusal says in a sentence why a manager was refused; other errors stay as they are.
func Refusal(err error) error {
	var refused *domain.ManagerChangeRefusedError
	if !errors.As(err, &refused) {
		return err
	}
	id := refused.Session
	switch refused.Reason {
	case domain.ManagerRefusedUnknownSession:
		return apierr.NotFound("SESSION_NOT_FOUND", fmt.Sprintf("There is no session %s.", id))
	case domain.ManagerRefusedNotWorker:
		if id == "" { // It is only being started.
			return apierr.Invalid("MANAGER_WORKERS_ONLY", "Only a worker can be started for a manager.", nil)
		}
		return apierr.Invalid("MANAGER_WORKERS_ONLY", fmt.Sprintf("Session %s is not a worker, so its manager cannot change.", id), nil)
	case domain.ManagerRefusedWorkerClosed:
		return apierr.Conflict("SESSION_CLOSED", fmt.Sprintf("Session %s is closed, so its manager cannot change.", id), nil)
	case domain.ManagerRefusedUnknown:
		return apierr.NotFound("MANAGER_NOT_FOUND", fmt.Sprintf("There is no session %s. Name an open manager.", id))
	case domain.ManagerRefusedClosed:
		return apierr.Conflict("MANAGER_CLOSED", fmt.Sprintf("Session %s is closed. Name an open manager.", id), nil)
	case domain.ManagerRefusedMoved:
		return apierr.Conflict("MANAGER_MOVED", fmt.Sprintf("Session %s moved to another computer. Name a manager on this one.", id), nil)
	case domain.ManagerRefusedElsewhere:
		return apierr.Invalid("MANAGER_ON_OTHER_COMPUTER", fmt.Sprintf("Session %s is on another computer. Name a manager on this one.", id), nil)
	case domain.ManagerRefusedHidden:
		return apierr.Invalid("MANAGER_NOT_ALLOWED", fmt.Sprintf("Session %s cannot be a manager. Name an open worker or the orchestrator.", id), nil)
	case domain.ManagerRefusedOtherProject:
		return apierr.Invalid("MANAGER_IN_OTHER_PROJECT", fmt.Sprintf("Session %s is in another project. Name a manager in the same one.", id), nil)
	case domain.ManagerRefusedSelf:
		return apierr.Invalid("MANAGER_IS_SELF", fmt.Sprintf("Session %s cannot be its own manager.", id), nil)
	case domain.ManagerRefusedLoop:
		return apierr.Conflict("MANAGER_LOOP", fmt.Sprintf("Session %s already reports to this session, directly or through others. Name another manager.", id), nil)
	}
	return err
}
