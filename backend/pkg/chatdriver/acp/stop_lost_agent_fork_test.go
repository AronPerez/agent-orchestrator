//go:build !windows

package acp

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

// lostAgent is a chat whose agent outlived its host, long after the service
// stopped looking for its end.
type lostAgent struct {
	whileRunning bool // The host died beside the service, so the session reads exited.
	shared       bool
	untold       bool // Nobody can tell whose process the agent is.
}

// loseHost leaves the agent of s with a running turn and command, an open
// question and a waiting message, and both marks that start the chat again.
func (c lostAgent) loseHost(t *testing.T) (s *startingTask, agent int, waiting string) {
	t.Helper()
	s = newTaskWhoseAgentOutlivesItsHost(t, func(s *startingTask) {
		s.hostGone = func(domain.SessionID) bool { return false }
	})
	waiting = s.askAndQueue()
	if !c.whileRunning {
		s.svc.StopAll(t.Context())
	}
	if c.shared {
		s.shareHost()
	}
	start := s.hostProcesses().AgentStart
	agent = s.killHost()
	if c.untold {
		path := filepath.Join(s.hostFolder(), "host.json")
		boot, _, _ := strings.Cut(start, " ")
		b, err := os.ReadFile(path)
		if err := errors.Join(err, os.WriteFile(path, []byte(strings.Replace(string(b), start, boot, 1)), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	reads := domain.ActivityExited
	if c.whileRunning {
		eventually(t, "the session never read exited", func() bool { return s.record().Activity.State == reads })
	} else {
		s.startAgain()
		reads = domain.ActivityWaitingInput
	}
	s.expectLost("before the stop", domain.ActivityStatusRunning, reads)
	for _, folder := range []string{resumeMarks, startMarks} {
		mark := s.mark(folder)
		if err := errors.Join(os.MkdirAll(filepath.Dir(mark), 0o700), os.WriteFile(mark, nil, 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	return s, agent, waiting
}

func (s *startingTask) requireMarks(want bool) {
	s.t.Helper()
	s.requireMark(resumeMarks, want)
	s.requireMark(startMarks, want)
}

// A stop ends an agent that outlived its host, whatever its session reads, and
// closes what it left open.
func TestAStopEndsAnAgentThatOutlivesItsHost(t *testing.T) {
	for name, tc := range map[string]lostAgent{
		"the session reads exited":  {whileRunning: true},
		"the session reads waiting": {},
		"it waits on a shared host": {shared: true},
	} {
		t.Run(name, func(t *testing.T) {
			s, agent, waiting := tc.loseHost(t)
			if rec, err := s.manager.ExitAgent(t.Context(), s.session); err != nil || rec.Activity.State != domain.ActivityExited {
				t.Fatalf("the stop = %s, %v, want it stopped", rec.Activity.State, err)
			}
			if !errors.Is(syscall.Kill(-agent, 0), syscall.ESRCH) {
				t.Fatal("the agent still runs")
			}
			s.expectLost("after the stop", domain.ActivityStatusFailed, domain.ActivityExited)
			if got := s.statusOf(domain.ActivityKindApproval); got != domain.ActivityStatusFailed {
				t.Errorf("the question reads %s, want it closed", got)
			}
			for i, turn := range s.turns() {
				if turn.State != domain.TurnStateFailed {
					t.Errorf("message %d reads %s, want failed", i+1, turn.State)
				}
			}
			s.requireCarriedReport(waiting, true)
			s.requireMarks(false)
			if _, err := s.manager.ExitAgent(t.Context(), s.session); !errors.Is(err, sessionmanager.ErrAgentExited) {
				t.Errorf("a second stop = %v, want the agent exited", err)
			}
			if _, err := s.manager.ResumeAgentWithMode(t.Context(), s.session); !errors.Is(err, ports.ErrChatRecoveryInconclusive) {
				t.Errorf("Resume = %v, want it refused as before", err)
			}
		})
	}
}

// A process nobody can tell apart is left alone. Then nothing is closed, and the
// chat still starts by itself once the computer restarted.
func TestAStopClosesNothingWhileTheAgentMayRun(t *testing.T) {
	for name, tc := range map[string]lostAgent{
		"the session reads exited":  {whileRunning: true, untold: true},
		"the session reads waiting": {untold: true},
	} {
		t.Run(name, func(t *testing.T) {
			s, agent, waiting := tc.loseHost(t)
			reads := s.record().Activity.State
			// Only a session that reads exited is told that a restart helps.
			if _, err := s.manager.ExitAgent(t.Context(), s.session); err == nil || errors.Is(err, sessionmanager.ErrAgentExited) ||
				errors.Is(err, sessionmanager.ErrRestartRequired) != tc.whileRunning {
				t.Fatalf("the stop = %v, want it refused until the computer restarts %v", err, tc.whileRunning)
			}
			if err := syscall.Kill(-agent, 0); err != nil {
				t.Fatalf("a process nobody can tell apart was ended: %v", err)
			}
			s.expectLost("after the stop", domain.ActivityStatusRunning, reads)
			if got := s.statusOf(domain.ActivityKindApproval); got != domain.ActivityStatusPending {
				t.Errorf("the question reads %s, want it left open", got)
			}
			s.waitForTurns(domain.TurnStateRunning, domain.TurnStateQueued)
			s.requireCarriedReport(waiting, false)
			s.requireMarks(true)
		})
	}
}

// An ordinary stop, and one of a chat that really stopped, answer as before.
func TestAStopOfALivingChatIsUnchanged(t *testing.T) {
	s := newTaskWithARunningCommand(t, true)
	if _, err := s.manager.ExitAgent(t.Context(), s.session); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the turn never ended", func() bool {
		turns := s.turns()
		return len(turns) == 1 && turns[0].State.Terminal()
	})
	if _, err := s.manager.ExitAgent(t.Context(), s.session); !errors.Is(err, sessionmanager.ErrAgentExited) {
		t.Fatalf("a second stop = %v, want the agent exited", err)
	}
	s.resume()
}

func TestMovingALostAgentKeepsItsRealQueue(t *testing.T) {
	for name, tc := range map[string]struct{ untold, failHold bool }{"refused": {untold: true}, "stopped": {}, "hold retry": {failHold: true}} {
		t.Run(name, func(t *testing.T) {
			s, _, waiting := (lostAgent{whileRunning: true, untold: tc.untold}).loseHost(t)
			s.failMoveHold = tc.failHold
			transfer, err := s.manager.PrepareTransfer(t.Context(), s.session, "trfirst00", domain.SessionTransferDestination{HostID: "other", ProjectID: "project"}, true)
			if tc.untold {
				if !errors.Is(err, sessionmanager.ErrRestartRequired) {
					t.Fatalf("move = %v, want restart required", err)
				}
				s.waitForTurns(domain.TurnStateRunning, domain.TurnStateQueued)
				if got := s.statusOf(domain.ActivityKindApproval); got != domain.ActivityStatusPending {
					t.Errorf("question = %s, want pending", got)
				}
				s.requireCarriedReport(waiting, false)
				return
			}
			if tc.failHold {
				if err == nil || err.Error() != "hold failed" {
					t.Fatalf("first move = %v, want hold failure", err)
				}
				s.waitForTurns(domain.TurnStateRunning, domain.TurnStateQueued)
				if got := s.statusOf(domain.ActivityKindApproval); got != domain.ActivityStatusPending {
					t.Fatalf("question = %s, want pending", got)
				}
				s.requireCarriedReport(waiting, false)
				if _, err := os.Stat(filepath.Join(s.hostedChat.folder, "transfer-queues", string(s.session)+".json")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("queue file after failed hold = %v, want absent", err)
				}
				s.failMoveHold = false
				transfer, err = s.manager.PrepareTransfer(t.Context(), s.session, "trfirst00", domain.SessionTransferDestination{HostID: "other", ProjectID: "project"}, true)
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(transfer.QueuedMessages) != 2 || transfer.QueuedMessages[0].Text != "Your last turn was stopped to move this session while it waited for the user's answer to a question or an approval. That request is closed. Ask again if you still need the answer." || !transfer.QueuedMessages[0].Sendable() || transfer.QueuedMessages[1].Text != "message second" || !transfer.QueuedMessages[1].Sendable() {
				t.Fatalf("moved queue = %+v", transfer.QueuedMessages)
			}
			report, found, err := s.st.GetReport(t.Context(), "report")
			if err != nil || !found || report.DeliveryState != domain.ReportClaimed {
				t.Fatalf("moved report = %+v, found=%v, err=%v", report, found, err)
			}
			if dropped, err := s.st.QueuedTurnDropped(t.Context(), waiting); err != nil || !dropped {
				t.Fatalf("source queued turn dropped = %v, %v; want true", dropped, err)
			}
			s.expectLost("after the move", domain.ActivityStatusFailed, domain.ActivityExited)
			if turns := s.turns(); len(turns) != 2 || turns[0].State != domain.TurnStateFailed {
				t.Fatalf("turns = %+v", turns)
			}
		})
	}
}
