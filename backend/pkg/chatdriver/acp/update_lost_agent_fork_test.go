//go:build !windows

package acp

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func (s *startingTask) updateWaitsFor() []domain.SessionWait {
	s.t.Helper()
	waits, err := s.manager.BusyHarnessSessions(s.t.Context(), domain.HarnessQwen)
	if err != nil {
		s.t.Fatal(err)
	}
	return waits
}

// An update waits for an agent that outlived its host, though its session reads
// exited, and never stops or starts anything in that session.
func TestAnUpdateWaitsForAnAgentThatOutlivesItsHost(t *testing.T) {
	s := newTaskWhoseAgentOutlivesItsHost(t)
	agent := s.killHost()
	eventually(t, "the session never read exited", func() bool { return s.record().Activity.State == domain.ActivityExited })
	want := []domain.SessionWait{{SessionID: s.session, Reason: domain.SessionWaitWorking}}
	if got := s.updateWaitsFor(); !slices.Equal(got, want) {
		t.Fatalf("the update waits for %v, want %v", got, want)
	}
	if got, err := s.manager.BusyHarnessSessions(t.Context(), domain.HarnessCodex); err != nil || len(got) != 0 {
		t.Fatalf("an update of another agent waits for %v (%v)", got, err)
	}
	if got, err := s.manager.StopHarnessSessions(t.Context(), domain.HarnessQwen); err != nil || len(got) != 0 {
		t.Fatalf("the update stopped %v (%v), and would start an agent there", got, err)
	}
	if err := syscall.Kill(-agent, 0); err != nil {
		t.Fatalf("the update ended the agent: %v", err)
	}
	s.killGroup(agent)
	if got := s.updateWaitsFor(); len(got) != 0 {
		t.Fatalf("with the agent gone the update waits for %v", got)
	}
}

// What the limits say of the worst case: nobody can tell whose process it is.
func TestAnUpdateWaitsForAnAgentNotProvenGoneUntilAComputerRestart(t *testing.T) {
	s := newTaskWhoseAgentOutlivesItsHost(t)
	start := s.hostProcesses().AgentStart
	boot, _, _ := strings.Cut(start, " ")
	agent := s.killHost()
	eventually(t, "the session never read exited", func() bool { return s.record().Activity.State == domain.ActivityExited })
	path := filepath.Join(s.hostFolder(), "host.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), start, boot, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	_, killErr := s.manager.Kill(t.Context(), s.session)
	t.Logf("archive: %v; archived %v; the agent runs %v", killErr, s.record().IsTerminated, syscall.Kill(-agent, 0) == nil)
	if got := s.updateWaitsFor(); len(got) != 1 {
		t.Fatalf("the update waits for %v, want the session", got)
	}
	s.killGroup(agent)
	s.restartComputer()
	if got := s.updateWaitsFor(); len(got) != 0 {
		t.Fatalf("after a restart of the computer the update waits for %v", got)
	}
}

// The look for lost agents runs while people resume their chats.
func TestAResumeBesideTheLookOfAnUpdateSucceeds(t *testing.T) {
	s := newTaskWithARunningCommand(t, false)
	for range 3 {
		if _, err := s.manager.ExitAgent(t.Context(), s.session); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		var looks sync.WaitGroup
		for range 4 {
			looks.Go(func() {
				for {
					select {
					case <-done:
						return
					default:
						_, _ = s.manager.BusyHarnessSessions(t.Context(), domain.HarnessQwen)
						_ = s.manager.StoppedAgentMayRun(domain.SessionRecord{ID: s.session, Harness: domain.HarnessQwen, Mode: domain.SessionModeChat, Activity: domain.Activity{State: domain.ActivityExited}})
					}
				}
			})
		}
		_, err := s.manager.ResumeAgentWithMode(t.Context(), s.session)
		close(done)
		looks.Wait()
		if err != nil {
			t.Fatalf("Resume beside the look = %v", err)
		}
		if !s.svc.HasLiveChatController(s.session) {
			t.Fatal("the resumed chat is not connected")
		}
	}
}
