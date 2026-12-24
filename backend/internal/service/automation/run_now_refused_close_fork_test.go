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

// Run now over an exited orchestrator that cannot be stopped says why and what
// to do. Any other failure to close it stays the general one. Neither queues a
// second run.
func TestRunNowSaysWhyTheLastRunCouldNotBeClosed(t *testing.T) {
	// The refusal as the session layer hands it over.
	refusal := apierr.Conflict("AGENT_STOP_UNCONFIRMED", "The session's agent could not be stopped", nil)
	refusal.Cause = errors.Errorf("kill: %w: %w", sessionmanager.ErrAgentStopUnconfirmed, ports.ErrChatRecoveryInconclusive)

	for _, tc := range []struct {
		name    string
		killErr error
		kind    apierr.Kind
		code    string
		message string
	}{
		{"the agent could not be stopped", refusal, apierr.KindConflict, "AGENT_STOP_UNCONFIRMED",
			"The last run could not be closed, so a new one was not started. Try again in a moment. If it keeps failing, restart this computer, then run it again."},
		{"another failure", errors.New("destroy runtime failed"), apierr.KindInternal, "AUTOMATION_RUN_FAILED", "Failed to run automation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRunNowFixture(t)
			f.svc.spawner = &recordingSpawner{killErr: tc.killErr}
			auto := f.createHourly(t, false)
			kind := domain.KindOrchestrator
			if _, err := f.svc.Update(f.ctx, auto.ID, UpdateInput{Kind: &kind}); err != nil {
				t.Fatalf("Update kind: %v", err)
			}
			first, err := f.svc.RunNow(f.ctx, auto.ID)
			if err != nil {
				t.Fatalf("RunNow: %v", err)
			}
			if _, ok, err := f.store.ClaimNextAutomationRun(f.ctx, *f.now, f.now.Add(time.Minute)); err != nil || !ok {
				t.Fatalf("claim ok=%v err=%v", ok, err)
			}
			rec := domain.SessionRecord{ProjectID: "p1", Kind: kind, Mode: domain.SessionModeChat, CreatedAt: *f.now, UpdatedAt: *f.now}
			rec.Activity.State = domain.ActivityExited
			session, err := f.store.CreateSession(f.ctx, rec)
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := f.store.MarkAutomationRunRunning(f.ctx, first.ID, session.ID, *f.now); err != nil || !ok {
				t.Fatalf("mark running ok=%v err=%v", ok, err)
			}

			_, err = f.svc.RunNow(f.ctx, auto.ID)
			var got *apierr.Error
			if !errors.As(err, &got) || got.Kind != tc.kind || got.Code != tc.code || got.Message != tc.message {
				t.Fatalf("RunNow = %#v, want %v %s %q", err, tc.kind, tc.code, tc.message)
			}
			runs, err := f.svc.Runs(f.ctx, domain.AutomationRunFilter{AutomationID: auto.ID})
			if err != nil {
				t.Fatal(err)
			}
			if len(runs.Items) != 1 || runs.Items[0].ID != first.ID {
				t.Fatalf("runs = %+v, want only the first", runs.Items)
			}
		})
	}
}
