package automation

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// lostAgentSpawner answers as the session layer does for a chat whose agent
// outlived its host: its resume is refused, and its agent may still run.
type lostAgentSpawner struct {
	*recordingSpawner
	lost      bool
	resumeErr error
	asked     []domain.SessionID
}

func (s *lostAgentSpawner) ResumeAutomationAgent(ctx context.Context, id domain.SessionID, owner string) error {
	return errors.Join(s.recordingSpawner.ResumeAutomationAgent(ctx, id, owner), s.resumeErr)
}

func (s *lostAgentSpawner) StoppedAgentMayRun(rec domain.SessionRecord) bool {
	s.asked = append(s.asked, rec.ID)
	return s.lost
}

// unreadableSessions is a store whose sessions cannot be read for now.
type unreadableSessions struct {
	*schedulerMemoryStore
	err error
}

func (s *unreadableSessions) GetSession(ctx context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	if s.err != nil {
		return domain.SessionRecord{}, false, s.err
	}
	return s.schedulerMemoryStore.GetSession(ctx, id)
}

// lastWorker is an automation whose last run left a chat that reads exited.
type lastWorker struct {
	store   *unreadableSessions
	spawner *lostAgentSpawner
	svc     *Service
}

func newLastWorker(rule string, continues bool) lastWorker {
	store, spawner, _ := guarded(rule)
	previousRun(store, domain.AutomationRunRunning, domain.ActivityExited)
	w := lastWorker{store: &unreadableSessions{schedulerMemoryStore: store}, spawner: &lostAgentSpawner{recordingSpawner: spawner, lost: true, resumeErr: errors.New("restart this computer")}}
	w.edit(func(a *domain.Automation, last *domain.SessionRecord) {
		a.ContinueSession, a.Harness = continues, domain.HarnessClaudeCode
		last.Harness, last.Mode = a.Harness, domain.SessionModeChat
	})
	ids := 0
	w.svc = New(Deps{Store: w.store, Spawner: w.spawner, NewID: func() string { ids++; return string(rune('a' + ids)) }})
	return w
}

func (w lastWorker) edit(change func(*domain.Automation, *domain.SessionRecord)) {
	a, last := w.store.automations["automation-1"], w.store.sessions["earlier-session"]
	change(&a, &last)
	w.store.automations[a.ID], w.store.sessions[last.ID] = a, last
}

// request queues a run that no schedule made: a Run now or a call.
func (w lastWorker) request(id domain.AutomationRunID, at time.Time, manual bool) {
	earlier := w.store.runs["earlier"]
	earlier.Status = domain.AutomationRunFailed
	w.store.runs["earlier"] = earlier
	w.edit(func(a *domain.Automation, _ *domain.SessionRecord) {
		a.NextRunAt = at.Add(1000 * time.Hour)
		if !manual {
			a.Trigger = domain.AutomationTriggerCall
		}
	})
	w.store.runs[id] = domain.AutomationRun{ID: id, AutomationID: "automation-1", ScheduledFor: at, Status: domain.AutomationRunPending, Manual: manual}
}

// passes runs the scheduler more than once at the same time: the first pass
// queues the run, the next ends the earlier one, and no later look may start it.
func (w lastWorker) passes(t *testing.T, at time.Time) {
	t.Helper()
	for range 4 {
		if err := w.svc.Tick(t.Context(), at); err != nil {
			t.Fatal(err)
		}
	}
}

func (w lastWorker) onlyRun(t *testing.T) domain.AutomationRun {
	t.Helper()
	runs := newRuns(w.store.schedulerMemoryStore)
	if len(runs) != 1 {
		t.Fatalf("runs = %+v, want one", runs)
	}
	return runs[0]
}

// A worker's run starts no agent beside the last one while that may still run,
// and the next due run starts as always once it is gone.
func TestARunStartsNoSecondAgentBesideALostOne(t *testing.T) {
	for _, tc := range []struct {
		name      string
		rule      string
		continues bool
		request   string // "", "manual" or "call"
		edit      func(*domain.Automation, *domain.SessionRecord)
		resumes   int
		status    domain.AutomationRunStatus
		message   string
	}{
		{name: "frequent, starts fresh", rule: everyHalfHour, status: domain.AutomationRunSkipped, message: skippedBusy},
		{name: "frequent, continues", rule: everyHalfHour, continues: true, resumes: 1, status: domain.AutomationRunSkipped, message: skippedBusy},
		{name: "daily, starts fresh", rule: onceADay, status: domain.AutomationRunFailed, message: lastRunNotClosedMessage},
		{name: "daily, continues", rule: onceADay, continues: true, resumes: 1, status: domain.AutomationRunFailed, message: lastRunNotClosedMessage},
		{name: "continues, but its agent setting changed", rule: everyHalfHour, continues: true, status: domain.AutomationRunSkipped, message: skippedBusy,
			edit: func(a *domain.Automation, _ *domain.SessionRecord) { a.Harness = domain.HarnessCodex }},
		{name: "same owner", rule: everyHalfHour, status: domain.AutomationRunSkipped, message: skippedBusy,
			edit: func(a *domain.Automation, last *domain.SessionRecord) { a.OwnerID, last.OwnerID = "a", "a" }},
		{name: "Run now of a frequent schedule", rule: everyHalfHour, request: "manual", status: domain.AutomationRunFailed, message: lastRunNotClosedMessage},
		{name: "called, continues", continues: true, request: "call", resumes: 1, status: domain.AutomationRunFailed, message: lastRunNotClosedMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newLastWorker(tc.rule, tc.continues)
			if tc.edit != nil {
				w.edit(tc.edit)
			}
			if tc.request != "" {
				w.request("asked", due, tc.request == "manual")
			}
			w.passes(t, due)
			run := w.onlyRun(t)
			if len(w.spawner.calls) != 0 || run.Status != tc.status || run.ErrorMessage != tc.message || run.SessionID != nil {
				t.Fatalf("%d new sessions, run = %s %q, want none and %s %q", len(w.spawner.calls), run.Status, run.ErrorMessage, tc.status, tc.message)
			}
			if len(w.spawner.resumed) != tc.resumes || len(w.spawner.kills) != 0 {
				t.Fatalf("resumes = %v, closes = %v, want %d and none", w.spawner.resumed, w.spawner.kills, tc.resumes)
			}
			if earlier := w.store.runs["earlier"]; earlier.Status != domain.AutomationRunFailed {
				t.Fatalf("the earlier run reads %s, want it ended", earlier.Status)
			}

			w.spawner.lost = false
			next := due.Add(30 * time.Minute)
			if tc.rule == onceADay {
				next = due.Add(24 * time.Hour)
			}
			if tc.request != "" {
				w.request("asked again", next, tc.request == "manual")
			}
			w.passes(t, next)
			if len(w.spawner.calls) != 1 {
				t.Fatalf("with the agent gone %d new sessions, want one", len(w.spawner.calls))
			}
		})
	}
}

// What the look for a lost agent must leave as it was.
func TestALostAgentHoldsNoOtherRun(t *testing.T) {
	for _, tc := range []struct {
		name      string
		continues bool
		called    bool
		resumed   bool
		deleted   bool
		edit      func(*domain.Automation, *domain.SessionRecord)
		closes    int
		spawns    int
	}{
		{name: "a resume that works comes first", continues: true, resumed: true},
		{name: "a call that starts fresh, which may overlap others", called: true, spawns: 1},
		{name: "a session of another owner", spawns: 1, edit: func(a *domain.Automation, last *domain.SessionRecord) { a.OwnerID, last.OwnerID = "a", "b" }},
		{name: "a deleted session", deleted: true, spawns: 1},
		{name: "an archived session", spawns: 1, edit: func(_ *domain.Automation, last *domain.SessionRecord) { last.IsTerminated = true }},
		{name: "an orchestrator, which is closed first", closes: 1, spawns: 1, edit: func(a *domain.Automation, last *domain.SessionRecord) {
			a.Kind, last.Kind = domain.KindOrchestrator, domain.KindOrchestrator
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newLastWorker(everyHalfHour, tc.continues)
			if tc.edit != nil {
				w.edit(tc.edit)
			}
			if tc.called {
				w.request("asked", due, false)
			}
			if tc.deleted {
				earlier := w.store.runs["earlier"]
				earlier.Status = domain.AutomationRunCompleted
				w.store.runs["earlier"] = earlier
				delete(w.store.sessions, "earlier-session")
			}
			if tc.resumed {
				w.spawner.resumeErr = nil
			}
			w.passes(t, due)
			if len(w.spawner.calls) != tc.spawns || len(w.spawner.kills) != tc.closes || len(w.spawner.asked) != 0 {
				t.Fatalf("%d new sessions, %d closes, asked about %v, want %d, %d and nothing", len(w.spawner.calls), len(w.spawner.kills), w.spawner.asked, tc.spawns, tc.closes)
			}
			if run := w.onlyRun(t); run.Status != domain.AutomationRunRunning || len(w.spawner.sent) != 1-tc.spawns {
				t.Fatalf("run = %s %q, sent %v", run.Status, run.ErrorMessage, w.spawner.sent)
			}
		})
	}
}

// Without an answer about the last session nothing starts: a scheduled run is
// given back and tried again, and a Run now ends with the error.
func TestAnUnreadableLastSessionStartsNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		manual bool
		status domain.AutomationRunStatus
		spawns int
	}{
		{name: "call", status: domain.AutomationRunPending, spawns: 1},
		{name: "Run now", manual: true, status: domain.AutomationRunFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newLastWorker(everyHalfHour, true)
			w.request("asked", due, tc.manual)
			w.store.err = errors.New("the database is busy")
			if err := w.svc.Tick(t.Context(), due); !errors.Is(err, w.store.err) {
				t.Fatalf("Tick = %v, want the read error", err)
			}
			if run := w.onlyRun(t); len(w.spawner.calls) != 0 || run.Status != tc.status || run.ErrorMessage != "the database is busy" {
				t.Fatalf("%d new sessions, run = %s %q", len(w.spawner.calls), run.Status, run.ErrorMessage)
			}
			w.store.err, w.spawner.lost = nil, false
			w.passes(t, due)
			if len(w.spawner.calls) != tc.spawns {
				t.Fatalf("once it can be read %d new sessions, want %d", len(w.spawner.calls), tc.spawns)
			}
		})
	}
}
