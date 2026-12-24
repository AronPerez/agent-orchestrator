package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// Recording an outcome marks a running run as closing, also for a run that
// completes, and finishing the run clears the mark.
func TestAutomationRunOutcomeMarksTheRunClosing(t *testing.T) {
	store := newTestStore(t)
	seedProject(t, store, "scheduled")
	ctx := context.Background()
	now := time.Date(2026, time.December, 4, 9, 0, 0, 0, time.UTC)
	if _, err := store.CreateAutomation(ctx, domain.Automation{
		ID: "automation-1", ProjectID: "scheduled", DisplayName: "Scan", Prompt: "Scan", Kind: domain.KindWorker,
		RRuleText: "FREQ=DAILY", Timezone: "UTC", Enabled: true, NextRunAt: now, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreateAutomationRun(ctx, domain.AutomationRun{
		ID: "run", AutomationID: "automation-1", ScheduledFor: now, Status: domain.AutomationRunSpawning, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	session, err := store.CreateSession(ctx, sampleRecord("scheduled"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.MarkAutomationRunRunning(ctx, "run", session.ID, now); err != nil {
		t.Fatal(err)
	}
	get := func() domain.AutomationRun {
		t.Helper()
		run, _, err := store.GetAutomationRun(ctx, "run")
		if err != nil {
			t.Fatal(err)
		}
		return run
	}
	if get().Closing() {
		t.Fatal("a run with nothing recorded reads as closing")
	}
	if ok, err := store.RecordAutomationRunOutcome(ctx, "run", "", now); err != nil || !ok {
		t.Fatalf("record = %v, %v", ok, err)
	}
	if run := get(); !run.Closing() || run.ErrorMessage != "" {
		t.Fatalf("run = closing %v, %q; want closing with no failure", run.Closing(), run.ErrorMessage)
	}
	if ok, err := store.CompleteAutomationRun(ctx, "run", now); err != nil || !ok {
		t.Fatalf("complete = %v, %v", ok, err)
	}
	if run := get(); run.Closing() || run.Status != domain.AutomationRunCompleted {
		t.Fatalf("run = %s, closing %v", run.Status, run.Closing())
	}
}
