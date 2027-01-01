//go:build !windows

package acp

import (
	"context"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/automation"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

// automationTask hands an automation the real session manager. A new session is
// only counted: whether one would start is the question.
type automationTask struct {
	*sessionmanager.Manager
	starts  int
	refused []error
}

func (a *automationTask) Spawn(context.Context, ports.SpawnConfig) (domain.Session, int, int, error) {
	a.starts++
	return domain.Session{}, 0, 0, apierr.Invalid("TEST_STOP", "stop after counting the start", nil)
}

func (a *automationTask) RequestAutomationKill(ctx context.Context, id domain.SessionID, _ string) (sessionmanager.KillResult, error) {
	return a.RequestKill(ctx, id)
}

func (a *automationTask) ResumeAutomationAgent(ctx context.Context, id domain.SessionID, _ string) error {
	_, err := a.ResumeAgentWithMode(ctx, id)
	a.refused = append(a.refused, err)
	return err
}

// An automation that continues its last run starts no second agent while the one
// that outlived its host still runs, and starts as always once it is gone.
func TestAnAutomationStartsNoSecondAgentBesideOneThatOutlivedItsHost(t *testing.T) {
	s := newTaskWhoseAgentOutlivesItsHost(t)
	ctx, now := t.Context(), time.Date(2026, time.December, 2, 9, 0, 0, 0, time.UTC)
	task := &automationTask{Manager: s.manager}
	svc := automation.New(automation.Deps{Store: s.st, Spawner: task, Clock: func() time.Time { return now }})
	enabled := true
	auto, err := svc.Create(ctx, automation.CreateInput{
		ProjectID: "project", DisplayName: "Triage", Prompt: "Go on", Kind: domain.KindWorker, Harness: domain.HarnessQwen,
		RRule: "FREQ=HOURLY;BYMINUTE=30;BYSECOND=0", Timezone: "UTC", Enabled: &enabled, ContinueSession: &enabled,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.st.CreateAutomationRun(ctx, domain.AutomationRun{ID: "first", AutomationID: auto.ID, ScheduledFor: now, Status: domain.AutomationRunPending, CreatedAt: now, UpdatedAt: now}); err != nil || !ok {
		t.Fatalf("create the first run: %v %v", ok, err)
	}
	if _, ok, err := s.st.ClaimNextAutomationRun(ctx, now, now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("claim the first run: %v %v", ok, err)
	}
	if ok, err := s.st.MarkAutomationRunRunning(ctx, "first", s.session, now); err != nil || !ok {
		t.Fatalf("start the first run: %v %v", ok, err)
	}
	// Two passes: the first queues the due run, the next ends the one before it.
	pass := func() {
		for range 2 {
			if err := svc.Tick(ctx, now); err != nil && !strings.Contains(err.Error(), "stop after counting") {
				t.Fatal(err)
			}
		}
	}

	agent := s.killHost()
	eventually(t, "the session never read exited", func() bool { return s.record().Activity.State == domain.ActivityExited })
	now = now.Add(30 * time.Minute)
	pass()
	if err := syscall.Kill(-agent, 0); err != nil {
		t.Fatalf("the agent was ended: %v", err)
	}
	if task.starts != 0 || len(task.refused) != 1 || task.refused[0] == nil {
		t.Fatalf("%d new sessions beside the agent, resumes = %v, want none and one refused", task.starts, task.refused)
	}
	runs, err := svc.Runs(ctx, domain.AutomationRunFilter{AutomationID: auto.ID})
	if err != nil || len(runs.Items) != 2 || runs.Items[0].Status != domain.AutomationRunSkipped || runs.Items[1].Status != domain.AutomationRunFailed {
		t.Fatalf("runs = %+v (%v), want the due one skipped and the first one failed", runs.Items, err)
	}

	s.killGroup(agent)
	now = now.Add(time.Hour)
	pass()
	if task.starts != 1 {
		t.Fatalf("with the agent gone %d new sessions, want one", task.starts)
	}
}
