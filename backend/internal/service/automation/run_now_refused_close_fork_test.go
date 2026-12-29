package automation

import (
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

const lastRunNotClosed = "The last run could not be closed, so a new one was not started. Try again in a moment. If it keeps failing, restart this computer, then run it again."

// stopRefusal is a refused close as the session layer hands it over.
func stopRefusal() error {
	refusal := apierr.Conflict("AGENT_STOP_UNCONFIRMED", "The session's agent could not be stopped", nil)
	refusal.Cause = errors.Errorf("kill: %w: %w", sessionmanager.ErrAgentStopUnconfirmed, ports.ErrChatRecoveryInconclusive)
	return refusal
}

// runningOrchestratorRun puts an orchestrator automation's run, a Run now or a
// scheduled one, in the running state over a session with this activity.
func (f runNowFixture) runningOrchestratorRun(t *testing.T, manual bool, activity domain.ActivityState) (domain.Automation, domain.AutomationRunID) {
	t.Helper()
	// A paused automation's scheduled run is never claimed.
	auto := f.createHourly(t, !manual)
	kind := domain.KindOrchestrator
	if _, err := f.svc.Update(f.ctx, auto.ID, UpdateInput{Kind: &kind}); err != nil {
		t.Fatalf("Update kind: %v", err)
	}
	id := domain.AutomationRunID("first")
	run := domain.AutomationRun{ID: id, AutomationID: auto.ID, ScheduledFor: *f.now, Status: domain.AutomationRunPending, CreatedAt: *f.now, UpdatedAt: *f.now}
	var created bool
	var err error
	if manual {
		_, created, err = f.store.InsertManualAutomationRun(f.ctx, run)
	} else {
		_, created, err = f.store.CreateAutomationRun(f.ctx, run)
	}
	if err != nil || !created {
		t.Fatalf("create run ok=%v err=%v", created, err)
	}
	if _, ok, err := f.store.ClaimNextAutomationRun(f.ctx, *f.now, f.now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("claim ok=%v err=%v", ok, err)
	}
	rec := domain.SessionRecord{ProjectID: "p1", Kind: kind, Mode: domain.SessionModeChat, CreatedAt: *f.now, UpdatedAt: *f.now}
	rec.Activity.State = activity
	session, err := f.store.CreateSession(f.ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := f.store.MarkAutomationRunRunning(f.ctx, id, session.ID, *f.now); err != nil || !ok {
		t.Fatalf("mark running ok=%v err=%v", ok, err)
	}
	return auto, id
}

// refusedRunNow presses Run now and checks the refusal, and that nothing new
// was queued behind the run with this id.
func (f runNowFixture) refusedRunNow(t *testing.T, auto domain.Automation, id domain.AutomationRunID, kind apierr.Kind, code, message string) *apierr.Error {
	t.Helper()
	_, err := f.svc.RunNow(f.ctx, auto.ID)
	var got *apierr.Error
	if !errors.As(err, &got) || got.Kind != kind || got.Code != code || got.Message != message {
		t.Fatalf("RunNow = %#v, want %v %s %q", err, kind, code, message)
	}
	if marked := got.Details["lastRunNotClosed"] == true; marked != (message == lastRunNotClosed) {
		t.Fatalf("details = %v beside %q", got.Details, message)
	}
	runs, err := f.svc.Runs(f.ctx, domain.AutomationRunFilter{AutomationID: auto.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs.Items) != 1 || runs.Items[0].ID != id {
		t.Fatalf("runs = %+v, want only %s", runs.Items, id)
	}
	return got
}

// Run now over an exited orchestrator that cannot be stopped says why and what
// to do. Any other failure to close it stays the general one.
func TestRunNowSaysWhyTheLastRunCouldNotBeClosed(t *testing.T) {
	for _, tc := range []struct {
		name    string
		killErr error
		kind    apierr.Kind
		code    string
		message string
	}{
		{"the agent could not be stopped", stopRefusal(), apierr.KindConflict, "AGENT_STOP_UNCONFIRMED", lastRunNotClosed},
		{"another failure", errors.New("destroy runtime failed"), apierr.KindInternal, "AUTOMATION_RUN_FAILED", "Failed to run automation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRunNowFixture(t)
			auto, id := f.runningOrchestratorRun(t, true, domain.ActivityExited)
			f.svc.spawner = &recordingSpawner{killErr: tc.killErr}
			f.refusedRunNow(t, auto, id, tc.kind, tc.code, tc.message)
		})
	}
}

// A run whose outcome is recorded but whose session is not closed yet is left to
// the scheduler. Run now over it says so, tries no close of its own, and queues
// a run once the scheduler has closed it.
func TestRunNowOverAClosingRunSaysTheLastRunCouldNotBeClosed(t *testing.T) {
	for _, manual := range []bool{true, false} {
		name := "scheduled run"
		if manual {
			name = "run now"
		}
		t.Run(name, func(t *testing.T) {
			f := newRunNowFixture(t)
			activity := domain.ActivityIdle
			if manual {
				activity = domain.ActivityExited
			}
			auto, id := f.runningOrchestratorRun(t, manual, activity)
			refusing := &recordingSpawner{killErr: stopRefusal()}
			f.svc.spawner = refusing
			if manual {
				f.refusedRunNow(t, auto, id, apierr.KindConflict, "AGENT_STOP_UNCONFIRMED", lastRunNotClosed)
			} else if ok, err := f.store.RecordAutomationRunOutcome(f.ctx, id, "", *f.now); err != nil || !ok {
				t.Fatalf("record outcome ok=%v err=%v", ok, err)
			}
			tried := len(refusing.kills)

			got := f.refusedRunNow(t, auto, id, apierr.KindConflict, "AUTOMATION_RUN_IN_PROGRESS", lastRunNotClosed)
			if got.Details["runId"] != string(id) || got.Details["status"] != string(domain.AutomationRunRunning) {
				t.Fatalf("details = %v, want run %s running", got.Details, id)
			}
			if len(refusing.kills) != tried {
				t.Fatalf("closes tried = %d, want %d: Run now tried one of its own", len(refusing.kills), tried)
			}

			f.svc.spawner = f.spawner
			if err := f.svc.Tick(f.ctx, *f.now); err != nil {
				t.Fatalf("Tick: %v", err)
			}
			next, err := f.svc.RunNow(f.ctx, auto.ID)
			if err != nil || next.ID == id || next.Status != domain.AutomationRunPending {
				t.Fatalf("RunNow = %+v, %v, want a new pending run", next, err)
			}
		})
	}
}

// A run that is still working is not one that could not be closed.
func TestRunNowOverAWorkingRunSaysItIsInProgress(t *testing.T) {
	for _, manual := range []bool{true, false} {
		f := newRunNowFixture(t)
		auto, id := f.runningOrchestratorRun(t, manual, domain.ActivityIdle)
		f.refusedRunNow(t, auto, id, apierr.KindConflict, "AUTOMATION_RUN_IN_PROGRESS",
			"This automation already has a run in progress (first)")
	}
}
