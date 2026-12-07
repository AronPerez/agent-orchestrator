package automation

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

const (
	everyHalfHour = "DTSTART:20261207T000000Z\nRRULE:FREQ=HOURLY;BYMINUTE=0,30;BYSECOND=0"
	onceADay      = "DTSTART:20261207T000000Z\nRRULE:FREQ=DAILY;BYHOUR=12;BYMINUTE=0;BYSECOND=0"
)

var due = time.Date(2026, time.December, 7, 12, 0, 0, 0, time.UTC)

// guarded is a scheduler with one automation due at 12:00.
func guarded(rule string) (*schedulerMemoryStore, *recordingSpawner, *Service) {
	store := newSchedulerStore()
	store.automations["automation-1"] = domain.Automation{
		ID: "automation-1", ProjectID: "scheduled", DisplayName: "Watch", Prompt: "Check", Kind: domain.KindWorker,
		Trigger: domain.AutomationTriggerSchedule, RRuleText: rule, Timezone: "UTC", Enabled: true, NextRunAt: due,
	}
	spawner := &recordingSpawner{store: store}
	ids := 0
	return store, spawner, New(Deps{Store: store, Spawner: spawner, NewID: func() string { ids++; return string(rune('a' + ids)) }})
}

// previousRun adds an earlier run in the given state, with its live session.
func previousRun(store *schedulerMemoryStore, status domain.AutomationRunStatus, state domain.ActivityState) {
	run := domain.AutomationRun{ID: "earlier", AutomationID: "automation-1", ScheduledFor: due.Add(-30 * time.Minute), Status: status}
	if status != domain.AutomationRunSpawning {
		id := domain.SessionID("earlier-session")
		run.SessionID = &id
		store.sessions[id] = domain.SessionRecord{ID: id, ProjectID: "scheduled", Kind: domain.KindWorker, Activity: domain.Activity{State: state}}
	}
	store.runs[run.ID] = run
}

func newRuns(store *schedulerMemoryStore) []domain.AutomationRun {
	var out []domain.AutomationRun
	for id, run := range store.runs {
		if id != "earlier" {
			out = append(out, run)
		}
	}
	return out
}

// Removing any one guard must make its case start a session.
func TestFrequentScheduleSkipsInsteadOfPilingUp(t *testing.T) {
	later := due.Add(time.Hour)
	for _, tc := range []struct {
		name   string
		setup  func(*schedulerMemoryStore)
		at     time.Time
		reason string
	}{
		{name: "previous run working", setup: func(s *schedulerMemoryStore) { previousRun(s, domain.AutomationRunRunning, domain.ActivityActive) }, reason: skippedBusy},
		{name: "previous run waiting for you", setup: func(s *schedulerMemoryStore) {
			previousRun(s, domain.AutomationRunRunning, domain.ActivityWaitingInput)
		}, reason: skippedBusy},
		{name: "previous run still starting", setup: func(s *schedulerMemoryStore) { previousRun(s, domain.AutomationRunSpawning, "") }, reason: skippedBusy},
		{name: "usage limit not reset", setup: func(s *schedulerMemoryStore) {
			previousRun(s, domain.AutomationRunFailed, domain.ActivityIdle)
			s.limits = map[domain.SessionID]*domain.ConversationUsageLimit{"earlier-session": {ResetsAt: &later}}
		}, reason: skippedLimited},
		{name: "usage limit with no reset time", setup: func(s *schedulerMemoryStore) {
			previousRun(s, domain.AutomationRunFailed, domain.ActivityIdle)
			s.limits = map[domain.SessionID]*domain.ConversationUsageLimit{"earlier-session": {}}
		}, reason: skippedLimited},
		{name: "three sessions open", setup: func(s *schedulerMemoryStore) { s.open = 3 }, reason: skippedOpen},
		{name: "missed by a whole interval", at: due.Add(30*time.Minute*6 + 31*time.Minute), reason: ""},
		{name: "woke up outside the hours", at: due.Add(10 * time.Hour).Add(45 * time.Minute), reason: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := everyHalfHour
			at := due.Add(10 * time.Second)
			if !tc.at.IsZero() {
				// A window rule, so the newest missed time is long past.
				rule = "DTSTART:20261207T000000Z\nRRULE:FREQ=HOURLY;BYHOUR=9,10,11,12;BYMINUTE=0,30;BYSECOND=0"
				at = tc.at
				tc.reason = skippedMissed
			}
			store, spawner, svc := guarded(rule)
			if tc.setup != nil {
				tc.setup(store)
			}
			if err := svc.Tick(context.Background(), at); err != nil {
				t.Fatalf("Tick: %v", err)
			}
			runs := newRuns(store)
			if len(spawner.calls) != 0 || len(runs) != 1 || runs[0].Status != domain.AutomationRunSkipped || runs[0].ErrorMessage != tc.reason {
				t.Fatalf("spawns = %d, runs = %+v; want one skipped run: %s", len(spawner.calls), runs, tc.reason)
			}
			if !store.automations["automation-1"].NextRunAt.After(at) {
				t.Fatalf("cursor did not move past %s: %s", at, store.automations["automation-1"].NextRunAt)
			}
		})
	}
}

// An idle unfinished run, a reset usage limit and a slightly late tick must not
// stop the schedule, and a daily schedule is never skipped.
func TestSchedulesThatStillStart(t *testing.T) {
	past := due.Add(-time.Minute)
	for _, tc := range []struct {
		name  string
		rule  string
		at    time.Time
		setup func(*schedulerMemoryStore)
	}{
		{name: "late within the interval", rule: everyHalfHour, at: due.Add(29 * time.Minute)},
		{name: "two sessions open", rule: everyHalfHour, setup: func(s *schedulerMemoryStore) { s.open = 2 }},
		{name: "usage limit reset", rule: everyHalfHour, setup: func(s *schedulerMemoryStore) {
			previousRun(s, domain.AutomationRunFailed, domain.ActivityIdle)
			s.limits = map[domain.SessionID]*domain.ConversationUsageLimit{"earlier-session": {ResetsAt: &past}}
		}},
		{name: "daily, hours late, sessions open", rule: onceADay, at: due.Add(9 * time.Hour), setup: func(s *schedulerMemoryStore) { s.open = 7 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, spawner, svc := guarded(tc.rule)
			if tc.setup != nil {
				tc.setup(store)
			}
			at := tc.at
			if at.IsZero() {
				at = due.Add(10 * time.Second)
			}
			if err := svc.Tick(context.Background(), at); err != nil {
				t.Fatalf("Tick: %v", err)
			}
			if len(spawner.calls) != 1 {
				t.Fatalf("spawns = %d, want 1 (runs %+v)", len(spawner.calls), newRuns(store))
			}
		})
	}
}

// Erroring on the missing next occurrence would lose the last run of a schedule
// with an end date.
func TestLastRunBeforeTheEndDateStartsAndEndsTheSchedule(t *testing.T) {
	store, spawner, svc := guarded(everyHalfHour + ";UNTIL=20261207T121500Z")
	for _, at := range []time.Time{due.Add(10 * time.Second), due.Add(time.Hour)} {
		if err := svc.Tick(context.Background(), at); err != nil {
			t.Fatalf("Tick: %v", err)
		}
	}
	rec := store.automations["automation-1"]
	if len(spawner.calls) != 1 || rec.EndedAt == nil || !rec.NextRunAt.Equal(due) {
		t.Fatalf("spawns = %d, ended = %v, next = %s; want one run and an ended schedule", len(spawner.calls), rec.EndedAt, rec.NextRunAt)
	}
}

func TestPausedStartsAreSkippedOnlyForFrequentSchedules(t *testing.T) {
	for rule, want := range map[string]domain.AutomationRunStatus{everyHalfHour: domain.AutomationRunSkipped, onceADay: domain.AutomationRunFailed} {
		store, spawner, svc := guarded(rule)
		spawner.spawnErr = apierr.Conflict("AUTO_SPAWN_PAUSED", "Automatic starts are paused", nil)
		_ = svc.Tick(context.Background(), due.Add(10*time.Second))
		runs := newRuns(store)
		if len(runs) != 1 || runs[0].Status != want {
			t.Fatalf("%s: runs = %+v, want %s", rule, runs, want)
		}
	}
}

// An ended automation comes back with a new limit or schedule, and stays ended
// while the old end still holds.
func TestUpdateRevivesAnEndedAutomation(t *testing.T) {
	now := due
	ended := due.Add(-time.Hour)
	zero, five, none, negative := int64(0), int64(5), int64(0), int64(-1)
	name, rule := "Renamed", "FREQ=DAILY;BYHOUR=9;BYMINUTE=0;BYSECOND=0"
	for _, tc := range []struct {
		name      string
		input     UpdateInput
		wantEnded bool
		wantLeft  *int64
	}{
		{name: "rename keeps it ended", input: UpdateInput{DisplayName: &name}, wantEnded: true, wantLeft: &zero},
		{name: "new schedule keeps a spent limit", input: UpdateInput{RRule: &rule}, wantEnded: true, wantLeft: &zero},
		{name: "more runs", input: UpdateInput{RunsLeft: &five}, wantLeft: &five},
		{name: "no limit", input: UpdateInput{RunsLeft: &none}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newSchedulerStore()
			store.automations["automation-1"] = domain.Automation{
				ID: "automation-1", ProjectID: "scheduled", DisplayName: "Watch", Prompt: "Check", Kind: domain.KindWorker,
				Trigger: domain.AutomationTriggerSchedule, RRuleText: everyHalfHour, Timezone: "UTC", Enabled: true,
				NextRunAt: ended, RunsLeft: &zero, EndedAt: &ended,
			}
			svc := New(Deps{Store: store, Clock: func() time.Time { return now }})
			got, err := svc.Update(context.Background(), "automation-1", tc.input)
			if err != nil {
				t.Fatalf("Update: %v", err)
			}
			if (got.EndedAt != nil) != tc.wantEnded {
				t.Fatalf("endedAt = %v, want ended %t", got.EndedAt, tc.wantEnded)
			}
			if (got.RunsLeft == nil) != (tc.wantLeft == nil) || (tc.wantLeft != nil && *got.RunsLeft != *tc.wantLeft) {
				t.Fatalf("runsLeft = %v, want %v", got.RunsLeft, tc.wantLeft)
			}
			if !tc.wantEnded && !got.NextRunAt.After(now) {
				t.Fatalf("revived next run = %s, want after %s", got.NextRunAt, now)
			}
			if _, err := svc.Update(context.Background(), "automation-1", UpdateInput{RunsLeft: &negative}); err == nil {
				t.Fatal("a negative runsLeft was accepted")
			}
		})
	}
}
