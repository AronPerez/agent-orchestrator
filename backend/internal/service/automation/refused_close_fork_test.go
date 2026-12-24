package automation

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

// refusingSpawner closes as the session manager does: the agent is recorded
// exited before its stop, and the close can then be refused.
type refusingSpawner struct {
	*recordingSpawner
	refuse bool
}

func (s *refusingSpawner) RequestAutomationKill(ctx context.Context, id domain.SessionID, owner string) (sessionmanager.KillResult, error) {
	if !s.refuse {
		return s.recordingSpawner.RequestAutomationKill(ctx, id, owner)
	}
	rec := s.store.sessions[id]
	rec.Activity.State = domain.ActivityExited
	s.store.sessions[id] = rec
	s.kills = append(s.kills, id)
	return sessionmanager.KillResult{}, errors.New("the agent could not be stopped")
}

// idleReadiness is the fake store with the real rule that only a live, idle
// session reads as finished.
type idleReadiness struct{ *schedulerMemoryStore }

func (s idleReadiness) AutomationSessionReadyToComplete(ctx context.Context, id domain.SessionID, runID domain.AutomationRunID, turnOnly bool, now time.Time) (bool, error) {
	if s.sessions[id].Activity.State != domain.ActivityIdle {
		return false, nil
	}
	return s.schedulerMemoryStore.AutomationSessionReadyToComplete(ctx, id, runID, turnOnly, now)
}

// Work that finished stays finished when its session will not close: the run
// holds the slot, the close is tried every pass, and the run then completes.
func TestFinishedRunSurvivesARefusedClose(t *testing.T) {
	for _, tc := range []struct {
		name    string
		kind    domain.SessionKind
		manual  bool
		restart bool
	}{
		{name: "scheduled worker", kind: domain.KindWorker},
		{name: "manual worker", kind: domain.KindWorker, manual: true},
		{name: "worker, service restarted between", kind: domain.KindWorker, restart: true},
		{name: "scheduled orchestrator", kind: domain.KindOrchestrator},
		{name: "manual orchestrator", kind: domain.KindOrchestrator, manual: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Date(2026, 10, 27, 3, 30, 0, 0, time.UTC)
			store := newSchedulerStore()
			store.ready = true
			started := now.Add(-time.Hour)
			store.automations["a"] = domain.Automation{ID: "a", Enabled: true, NextRunAt: now.Add(24 * time.Hour), LastRunAt: &now, Kind: tc.kind}
			runID, sid := domain.AutomationRunID("first"), domain.SessionID("session")
			store.runs[runID] = domain.AutomationRun{ID: runID, AutomationID: "a", Status: domain.AutomationRunRunning, SessionID: &sid, ScheduledFor: started, Manual: tc.manual}
			store.sessions[sid] = domain.SessionRecord{ID: sid, Kind: tc.kind, Activity: domain.Activity{State: domain.ActivityIdle}, AutomationRunID: &runID}
			store.runs["next"] = domain.AutomationRun{ID: "next", AutomationID: "a", Status: domain.AutomationRunPending, ScheduledFor: now}
			spawner := &refusingSpawner{recordingSpawner: &recordingSpawner{store: store}, refuse: true}
			newService := func() *Service {
				return New(Deps{Store: idleReadiness{store}, Spawner: spawner, Clock: func() time.Time { return now }})
			}
			svc := newService()

			for pass := 1; pass <= 3; pass++ {
				if err := svc.Tick(ctx, now); err == nil {
					t.Fatalf("pass %d: no error although the close was refused", pass)
				}
				run := store.runs[runID]
				if run.Status != domain.AutomationRunRunning || len(spawner.kills) != pass || len(spawner.calls) != 0 {
					t.Fatalf("pass %d: run %s %q, %d closes tried, %d next runs", pass, run.Status, run.ErrorMessage, len(spawner.kills), len(spawner.calls))
				}
			}
			if err := svc.closeEndedManualRun(ctx, store.runs[runID], now); err != nil || len(spawner.kills) != 3 {
				t.Fatalf("Run now over a closing run = %v after %d closes, want it left alone", err, len(spawner.kills))
			}

			spawner.refuse = false
			if tc.restart {
				svc = newService()
				if err := svc.Reconcile(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if err := svc.Tick(ctx, now); err != nil {
				t.Fatal(err)
			}
			if run := store.runs[runID]; run.Status != domain.AutomationRunCompleted || run.ErrorMessage != "" {
				t.Fatalf("run = %s %q, want completed", run.Status, run.ErrorMessage)
			}
			if !store.sessions[sid].IsTerminated || len(spawner.calls) != 1 {
				t.Fatalf("session closed = %v, %d next runs, want closed and one", store.sessions[sid].IsTerminated, len(spawner.calls))
			}
		})
	}
}

// A failure that was decided before the refused close is still the run's end.
func TestExitedRunKeepsItsFailureThroughARefusedClose(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 10, 27, 3, 30, 0, 0, time.UTC)
	store := newSchedulerStore()
	store.automations["a"] = domain.Automation{ID: "a", Enabled: true, NextRunAt: now.Add(24 * time.Hour), Kind: domain.KindOrchestrator}
	runID, sid := domain.AutomationRunID("first"), domain.SessionID("session")
	store.runs[runID] = domain.AutomationRun{ID: runID, AutomationID: "a", Status: domain.AutomationRunRunning, SessionID: &sid, ScheduledFor: now, Manual: true}
	store.sessions[sid] = domain.SessionRecord{ID: sid, Kind: domain.KindOrchestrator, Activity: domain.Activity{State: domain.ActivityExited}, AutomationRunID: &runID}
	spawner := &refusingSpawner{recordingSpawner: &recordingSpawner{store: store}, refuse: true}
	svc := New(Deps{Store: store, Spawner: spawner, Clock: func() time.Time { return now }})

	if err := svc.Tick(ctx, now); err == nil {
		t.Fatal("no error although the close was refused")
	}
	spawner.refuse = false
	if err := svc.Tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	if run := store.runs[runID]; run.Status != domain.AutomationRunFailed || run.ErrorMessage != exitedBeforeDoneMessage || !store.sessions[sid].IsTerminated {
		t.Fatalf("run = %s %q, session closed %v", run.Status, run.ErrorMessage, store.sessions[sid].IsTerminated)
	}
}
