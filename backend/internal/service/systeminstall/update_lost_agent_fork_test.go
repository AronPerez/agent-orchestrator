package systeminstall

import (
	"slices"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// StoppedAgentMayRun takes every stopped session whose ID says so for one whose
// agent outlived its chat's host.
func (*idleCoordinatorStub) StoppedAgentMayRun(rec domain.SessionRecord) bool {
	return rec.Activity.State == domain.ActivityExited && rec.ID == "lost"
}

func lostSession(target Target) domain.SessionRecord {
	return domain.SessionRecord{ID: "lost", Harness: domain.AgentHarness(target), Activity: domain.Activity{State: domain.ActivityExited}}
}

// A session that reads stopped keeps the installer out while its agent may run.
func TestAnAgentThatOutlivedItsHostIsInUse(t *testing.T) {
	for name, tc := range map[string]struct {
		id     domain.SessionID
		target Target
		want   int
	}{
		"its agent may run":         {"lost", TargetAuggie, 1},
		"its agent is gone":         {"stopped", TargetAuggie, 0},
		"its agent is another kind": {"lost", TargetCodex, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s, coordinator, ran := windowsIdleService(t, false)
			rec := lostSession(tc.target)
			rec.ID = tc.id
			*coordinator.sessions = []domain.SessionRecord{rec}
			var active *HarnessActiveError
			if _, err := s.StartAgentOperation(t.Context(), TargetAuggie, "npm", AgentOperationReinstall, ""); errors.As(err, &active) != (tc.want > 0) {
				t.Fatalf("reinstall = %v, want it refused %v", err, tc.want > 0)
			}
			s.workers.Wait()
			if tc.want > 0 && len(*ran) != 0 {
				t.Fatalf("the installer ran beside the agent: %v", *ran)
			}
			inUse := s.updateInUse(t.Context(), TargetAuggie, UpdateAdvisory{MaintenanceMethod: "npm"})
			if got := inUse != nil && slices.Equal(inUse.SessionIDs, []string{"lost"}); got != (tc.want > 0) {
				t.Fatalf("the update card names %+v, want the session %v", inUse, tc.want > 0)
			}
		})
	}
}

// The agent's host can die after the last look at what the update waits for.
func TestAnAgentLostJustBeforeTheInstallerHoldsTheUpdate(t *testing.T) {
	s, coordinator, ran := windowsIdleService(t, false)
	*coordinator.sessions = append(*coordinator.sessions, lostSession(TargetAuggie))
	coordinator.unstopped = "lost"
	if _, err := s.StartAgentOperation(t.Context(), TargetAuggie, "npm", AgentOperationUpdate, ""); err != nil {
		t.Fatal(err)
	}
	job := waitForJob(t, s, TargetAuggie, func(Job) bool {
		coordinator.mu.Lock()
		defer coordinator.mu.Unlock()
		return len(coordinator.resumed) > 0 || len(*ran) > 0
	})
	coordinator.mu.Lock()
	if len(*ran) != 0 || len(coordinator.resumed) != 1 || !slices.Equal(coordinator.resumed[0], []domain.SessionID{"auggie-1"}) {
		t.Errorf("ran %v, resumed %v, want only the session put to sleep to come back", *ran, coordinator.resumed)
	}
	coordinator.mu.Unlock()
	if job.Status == StatusWaitingForIdle {
		if _, err := s.CancelAgentOperation(t.Context(), TargetAuggie); err != nil {
			t.Fatal(err)
		}
	}
	s.workers.Wait()
}

// An installer that keeps the running release goes ahead, and leaves that release.
func TestAnUpdateBesideALostAgentKeepsItsRelease(t *testing.T) {
	s := newTestService("darwin", "brew")
	s.sessions = sessionListerStub{sessions: []domain.SessionRecord{lostSession(TargetOpencode)}}
	s.SetIdleUpdateCoordinator(&idleCoordinatorStub{})
	s.updateWhenIdle = true
	plan := Plan{Target: TargetOpencode, Method: "homebrew", UpdateWhileRunning: UpdateWhileRunningSafe}
	if beside, err := s.gateRunningSessions(t.Context(), TargetOpencode, AgentOperationUpdate, plan); err != nil || !beside {
		t.Fatalf("beside sessions = %v, %v; want the update to run and keep the old release", beside, err)
	}
}
