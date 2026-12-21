package daemon

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	decisionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/decision"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

type fakeDecisionSessionSender struct {
	id         domain.SessionID
	message    string
	deliveryID string
	at         time.Time
	err        error
}

func (s *fakeDecisionSessionSender) DeliverDecisionAnswer(_ context.Context, id domain.SessionID, message, deliveryID string, at time.Time) error {
	s.id, s.message, s.deliveryID, s.at = id, message, deliveryID, at
	return s.err
}

func TestDecisionMessengerSendsAsThePersonAndNamesEndedSessions(t *testing.T) {
	at := time.Date(2026, 11, 17, 12, 30, 0, 0, time.UTC)
	sender := &fakeDecisionSessionSender{}
	messenger := decisionMessenger{sessions: sender}
	if err := messenger.DeliverAsPerson(context.Background(), "w-1", "hello", "dent-1", at); err != nil {
		t.Fatal(err)
	}
	if sender.id != "w-1" || sender.message != "hello" || sender.deliveryID != "dent-1" || !sender.at.Equal(at) {
		t.Fatalf("send = %+v", sender)
	}

	for _, ended := range []error{sessionmanager.ErrNotFound, sessionmanager.ErrTerminated, sessionmanager.ErrAgentExited} {
		sender.err = fmt.Errorf("send failed: %w", ended)
		err := messenger.DeliverAsPerson(context.Background(), "w-1", "hello", "dent-1", at)
		if !errors.Is(err, decisionsvc.ErrSessionEnded) || !errors.Is(err, ended) {
			t.Errorf("DeliverAsPerson(%v) = %v, want ErrSessionEnded wrapping source", ended, err)
		}
	}

	busy := errors.New("composer busy")
	sender.err = busy
	if err := messenger.DeliverAsPerson(context.Background(), "w-1", "hello", "dent-1", at); !errors.Is(err, busy) || errors.Is(err, decisionsvc.ErrSessionBusy) || errors.Is(err, decisionsvc.ErrSessionEnded) {
		t.Fatalf("DeliverAsPerson(other) = %v", err)
	}

	sender.err = fmt.Errorf("send failed: %w", sessionmanager.ErrResumeInProgress)
	if err := messenger.DeliverAsPerson(context.Background(), "w-1", "hello", "dent-1", at); !errors.Is(err, sessionmanager.ErrResumeInProgress) || !errors.Is(err, decisionsvc.ErrSessionBusy) || errors.Is(err, decisionsvc.ErrSessionEnded) {
		t.Errorf("DeliverAsPerson(resuming) = %v, want ErrSessionBusy wrapping ErrResumeInProgress", err)
	}

	sender.err = fmt.Errorf("send failed: %w", sessionmanager.ErrOperationInProgress)
	if err := messenger.DeliverAsPerson(context.Background(), "w-1", "hello", "dent-1", at); !errors.Is(err, sessionmanager.ErrOperationInProgress) || !errors.Is(err, decisionsvc.ErrSessionBusy) || errors.Is(err, decisionsvc.ErrSessionEnded) {
		t.Errorf("DeliverAsPerson(changing) = %v, want ErrSessionBusy wrapping ErrOperationInProgress", err)
	}

	sender.err = fmt.Errorf("send failed: %w", sessionmanager.ErrDeliveryUnconfirmed)
	if err := messenger.DeliverAsPerson(context.Background(), "w-1", "hello", "dent-1", at); !errors.Is(err, ports.ErrDeliveryUnconfirmed) || errors.Is(err, decisionsvc.ErrSessionEnded) {
		t.Fatalf("DeliverAsPerson(unconfirmed) = %v, want ambiguous ErrDeliveryUnconfirmed", err)
	}
}
