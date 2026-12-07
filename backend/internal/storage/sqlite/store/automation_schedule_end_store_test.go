package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A run limit counts started scheduled runs only, ends the schedule with the
// last one, and survives a save of other settings. A streak of identical skips
// is one row.
func TestAutomationRunLimitAndSkipStreaks(t *testing.T) {
	store := newTestStore(t)
	seedProject(t, store, "scheduled")
	ctx := context.Background()
	base := time.Date(2026, time.December, 7, 9, 0, 0, 0, time.UTC)
	two := int64(2)
	if _, err := store.CreateAutomation(ctx, domain.Automation{
		ID: "automation-1", ProjectID: "scheduled", DisplayName: "Watch", Prompt: "Check",
		Kind: domain.KindWorker, RRuleText: "FREQ=HOURLY", Timezone: "UTC", Enabled: true,
		NextRunAt: base, CreatedAt: base, UpdatedAt: base, RunsLeft: &two,
	}); err != nil {
		t.Fatalf("CreateAutomation: %v", err)
	}
	at := func(i int) time.Time { return base.Add(time.Duration(i) * time.Hour) }
	materialize := func(i int, id domain.AutomationRunID, status domain.AutomationRunStatus, reason string) {
		t.Helper()
		applied, err := store.MaterializeAutomationRuns(ctx, "automation-1", at(i), []domain.AutomationRun{{
			ID: id, AutomationID: "automation-1", ScheduledFor: at(i), Status: status, ErrorMessage: reason, CreatedAt: at(i), UpdatedAt: at(i),
		}}, at(i), at(i+1), at(i))
		if err != nil || !applied {
			t.Fatalf("materialize %s: applied=%v err=%v", id, applied, err)
		}
	}
	definition := func() domain.Automation {
		t.Helper()
		rec, _, err := store.GetAutomation(ctx, "automation-1")
		if err != nil {
			t.Fatal(err)
		}
		return rec
	}
	statuses := func() map[domain.AutomationRunID]domain.AutomationRunStatus {
		t.Helper()
		page, err := store.ListAutomationRuns(ctx, domain.AutomationRunFilter{AutomationID: "automation-1", Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		out := map[domain.AutomationRunID]domain.AutomationRunStatus{}
		for _, run := range page.Items {
			out[run.ID] = run.Status
		}
		return out
	}

	materialize(0, "skip-1", domain.AutomationRunSkipped, "busy")
	materialize(1, "skip-2", domain.AutomationRunSkipped, "busy")
	materialize(2, "skip-3", domain.AutomationRunSkipped, "open")
	if got := statuses(); len(got) != 2 || got["skip-2"] != "" {
		t.Fatalf("runs = %v, want one row per skip streak", got)
	}

	start := func(i int, id domain.AutomationRunID) {
		t.Helper()
		materialize(i, id, domain.AutomationRunPending, "")
		claimed, ok, err := store.ClaimNextAutomationRun(ctx, at(i), at(i).Add(time.Minute))
		if err != nil || !ok || claimed.ID != id {
			t.Fatalf("claim %s: %v %v %v", id, claimed.ID, ok, err)
		}
		session := sampleRecord("scheduled")
		created, err := store.CreateSession(ctx, session)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := store.MarkAutomationRunRunning(ctx, id, created.ID, at(i)); err != nil || !ok {
			t.Fatalf("mark running %s: %v %v", id, ok, err)
		}
		if ok, err := store.CompleteAutomationRun(ctx, id, at(i)); err != nil || !ok {
			t.Fatalf("complete %s: %v %v", id, ok, err)
		}
	}
	start(3, "first")
	if rec := definition(); rec.RunsLeft == nil || *rec.RunsLeft != 1 || rec.EndedAt != nil {
		t.Fatalf("after one start runsLeft=%v endedAt=%v", rec.RunsLeft, rec.EndedAt)
	}
	// A save that does not name the limit must not restore the older count.
	stale := definition()
	stale.DisplayName, stale.RunsLeft = "Renamed", &two
	if ok, err := store.UpdateAutomation(ctx, stale); err != nil || !ok {
		t.Fatalf("UpdateAutomation: %v %v", ok, err)
	}
	if rec := definition(); *rec.RunsLeft != 1 {
		t.Fatalf("a rename changed runsLeft to %d", *rec.RunsLeft)
	}
	start(4, "second")
	rec := definition()
	if rec.RunsLeft == nil || *rec.RunsLeft != 0 || rec.EndedAt == nil {
		t.Fatalf("after the last start runsLeft=%v endedAt=%v", rec.RunsLeft, rec.EndedAt)
	}
	due, err := store.ListDueAutomations(ctx, at(48), 10)
	if err != nil || len(due) != 0 {
		t.Fatalf("an ended automation is still due: %v %v", due, err)
	}
	if open, err := store.CountOpenAutomationSessions(ctx, "automation-1"); err != nil || open != 2 {
		t.Fatalf("open sessions = %d, %v; want 2", open, err)
	}
	if limit, err := store.SessionUsageLimit(ctx, "scheduled-1"); err != nil || limit != nil {
		t.Fatalf("a session with no turns is limited: %v %v", limit, err)
	}
}

// The scheduler holds a frequent schedule while the last run's chat is stopped
// at a usage limit, so the refusal must be read from the newest finished turn
// even with a later message queued behind it.
func TestSessionUsageLimitReadsTheNewestFinishedTurn(t *testing.T) {
	ctx := context.Background()
	s, session, conversation := seededChatConversation(t)
	appendBranchPrompt(t, s, session, conversation, "generation-root", "limited", "check the build")
	if err := s.SettleTurnByID(ctx, "turn-limited", domain.TurnStateFailed, "Usage limit reached; resets in 1 hour", testNow); err != nil {
		t.Fatal(err)
	}
	appendBranchPrompt(t, s, session, conversation, "generation-root", "queued", "next run")
	limit, err := s.SessionUsageLimit(ctx, session.ID)
	if err != nil || limit == nil {
		t.Fatalf("limit = %+v, %v; want the refusal", limit, err)
	}
	if err := s.SettleTurnByID(ctx, "turn-queued", domain.TurnStateCompleted, "", testNow.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if limit, err := s.SessionUsageLimit(ctx, session.ID); err != nil || limit != nil {
		t.Fatalf("limit after a completed turn = %+v, %v; want none", limit, err)
	}
}

// A run still waiting when a later time is skipped is stale: starting it would
// undo the skip, whether or not the skip added its own row.
func TestSkippedOccurrenceRetiresOlderWaitingRuns(t *testing.T) {
	store := newTestStore(t)
	seedProject(t, store, "scheduled")
	ctx := context.Background()
	base := time.Date(2026, time.December, 7, 9, 0, 0, 0, time.UTC)
	if _, err := store.CreateAutomation(ctx, domain.Automation{
		ID: "automation-1", ProjectID: "scheduled", DisplayName: "Watch", Prompt: "Check",
		Kind: domain.KindWorker, RRuleText: "FREQ=HOURLY", Timezone: "UTC", Enabled: true,
		NextRunAt: base, CreatedAt: base, UpdatedAt: base,
	}); err != nil {
		t.Fatalf("CreateAutomation: %v", err)
	}
	at := func(i int) time.Time { return base.Add(time.Duration(i) * time.Hour) }
	for i, run := range []domain.AutomationRun{
		{ID: "skip-1", Status: domain.AutomationRunSkipped, ErrorMessage: "missed"},
		{ID: "waiting", Status: domain.AutomationRunPending},
		{ID: "skip-2", Status: domain.AutomationRunSkipped, ErrorMessage: "missed"},
	} {
		run.AutomationID, run.ScheduledFor, run.CreatedAt, run.UpdatedAt = "automation-1", at(i), at(i), at(i)
		if applied, err := store.MaterializeAutomationRuns(ctx, "automation-1", at(i), []domain.AutomationRun{run}, at(i), at(i+1), at(i)); err != nil || !applied {
			t.Fatalf("materialize %s: %v %v", run.ID, applied, err)
		}
	}
	if claimed, ok, err := store.ClaimNextAutomationRun(ctx, at(2), at(2).Add(time.Minute)); err != nil || ok {
		t.Fatalf("claimed stale run %s: %v", claimed.ID, err)
	}
	waiting, _, err := store.GetAutomationRun(ctx, "waiting")
	if err != nil || waiting.Status != domain.AutomationRunSkipped || waiting.ErrorMessage != "missed" {
		t.Fatalf("waiting run = %+v, %v; want skipped", waiting, err)
	}
}
