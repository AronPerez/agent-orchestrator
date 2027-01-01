package acp

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
)

const (
	hostUp       = "once the host runs"
	whileResumes = "in order, while the agent resumes"
	beforeClaim  = "before the queue is taken"
	afterClaim   = "after the queue is taken"
	afterAttempt = "after the send is marked tried"
)

func (s startStore) RecordProviderInput(ctx context.Context, turnID, text string) error {
	s.task.reach(afterClaim)
	return s.Store.RecordProviderInput(ctx, turnID, text)
}

func (s startStore) MarkTurnProviderDeliveryAttempted(ctx context.Context, turnID string) error {
	err := s.Store.MarkTurnProviderDeliveryAttempted(ctx, turnID)
	s.task.reach(afterAttempt)
	return err
}

func (s *startingTask) fallAsleep() {
	s.t.Helper()
	eventually(s.t, "the session never got idle", func() bool { return s.record().Activity.State == domain.ActivityIdle })
	// The service only tries: while anything is still busy it says no, and asks again later.
	eventually(s.t, "the session never went to sleep", func() bool {
		quiet := s.record()
		quiet.Activity.LastActivityAt = time.Now().Add(-chatsvc.IdleBeforeHibernate - time.Minute)
		if err := s.st.UpdateSession(s.t.Context(), quiet); err != nil {
			s.t.Fatal(err)
		}
		asleep, err := s.svc.HibernateChat(s.t.Context(), s.session)
		if err != nil {
			s.t.Fatalf("HibernateChat = %v", err)
		}
		return asleep
	})
	_ = os.Remove(filepath.Join(s.agent, "outbox"))
}

func (s *startingTask) logMessage(when string) domain.ConversationTurn {
	s.t.Helper()
	turn := s.turns()[1]
	s.t.Logf("%s: message is %s, delivery %s, error %q; asleep=%v activity=%s live=%v; agent got %d", when, turn.State, turn.ProviderDeliveryState,
		turn.ErrorMessage, s.record().HibernatedAt != nil, s.record().Activity.State, s.svc.HasLiveChatController(s.session), s.arrived())
	return turn
}

func TestAMessageSurvivesAServiceStoppedDuringAWake(t *testing.T) {
	for name, test := range map[string]struct {
		at       string
		hostGone bool
		tried    bool
	}{
		beforeTheAgent:                      {at: beforeTheAgent},
		hostUp:                              {at: hostUp},
		whileResumes:                        {at: whileResumes},
		beforeClaim:                         {at: beforeClaim},
		afterClaim:                          {at: afterClaim},
		afterClaim + ", with its host gone": {at: afterClaim, hostGone: true},
		afterAttempt:                        {at: afterAttempt, tried: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStartingTask(t, domain.HarnessQwen)
			s.sleeps = true
			connect := s.connect
			s.connect = func(ctx context.Context, cfg persistenthost.Config) (*persistenthost.Transport, error) {
				transport, err := connect(ctx, cfg)
				if err == nil && s.killAt == hostUp {
					_ = transport.Stdin.Close()
					s.reach(hostUp)
				}
				return transport, err
			}
			s.serve()
			s.spawn(ports.SpawnConfig{Prompt: "first"})
			s.waitUntilStarted()
			s.waitForArrival(1)
			s.answerPrompt(1)
			s.waitForTurns(domain.TurnStateCompleted)
			s.fallAsleep()

			running, shutdown := context.WithCancel(t.Context())
			defer shutdown()
			manager := s.manager
			s.svc.SetWakeCallback(func(ctx context.Context, id domain.SessionID) error {
				wakeCtx, cancel := context.WithCancel(ctx)
				defer cancel()
				defer context.AfterFunc(running, cancel)()
				return manager.WakeHibernatedChat(wakeCtx, id)
			})
			hold := filepath.Join(s.agent, "hold-resume")
			if test.at == whileResumes {
				if err := os.WriteFile(hold, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			s.killAt = test.at
			s.say("cold")
			if test.at == whileResumes {
				eventually(t, "the agent was never asked to resume", func() bool { return len(s.requestIDs("session/resume")) > 0 })
				shutdown()
				eventually(t, "the wake never stopped", func() bool { return s.hostGone(s.session) })
				s.svc.StopAll(context.Background())
				s.killAt = ""
				_ = os.Remove(hold)
			} else {
				s.kill()
			}
			if test.hostGone {
				s.stopHost()
			}
			s.logMessage("service stopped")

			s.startAgain()
			time.Sleep(500 * time.Millisecond)
			if turn := s.logMessage("service started again"); test.tried && s.arrived() != 1 {
				t.Fatalf("a message that may have arrived was sent again on its own: %+v", turn)
			} else if test.tried {
				return
			}
			if !s.svc.HasLiveChatController(s.session) {
				s.resume()
				time.Sleep(500 * time.Millisecond)
				s.logMessage("agent resumed")
			}
			for range 2 {
				turn := s.turns()[1]
				if turn.State != domain.TurnStateFailed {
					break
				}
				_, err := s.svc.RetryTurn(t.Context(), s.session, turn.ID)
				time.Sleep(300 * time.Millisecond)
				t.Logf("Retry = %v", err)
				s.logMessage("after Retry")
			}
			if got := s.arrived() - 1; got != 1 {
				t.Fatalf("the agent got the message %d times, want once", got)
			}
		})
	}
}
