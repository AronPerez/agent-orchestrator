package backlog

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

type fakeCapacity struct {
	memory    bool
	full      map[domain.AgentHarness]bool
	resets    *time.Time
	preferred domain.AgentHarness
	// onAsk runs while an account is being checked.
	onAsk func()
	// Each project's pass asks from its own goroutine.
	mu    sync.Mutex
	asked []string
}

func (f *fakeCapacity) MemoryCritical(context.Context) bool { return f.memory }

func (f *fakeCapacity) DefaultHarness(context.Context, bool) domain.AgentHarness { return f.preferred }

func (f *fakeCapacity) AccountFull(_ context.Context, harness domain.AgentHarness, model string, _ bool) (bool, *time.Time) {
	if f.onAsk != nil {
		f.onAsk()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, string(harness)+"/"+model)
	return f.full[harness], f.resets
}

func heldHarness(t *testing.T, capacity *fakeCapacity, projects ...domain.ProjectRecord) *harness {
	t.Helper()
	h := newHarness(t, projects...)
	h.svc.capacity = capacity
	return h
}

func claudeProject(id string) domain.ProjectRecord {
	record := project(id, 10, 10)
	record.Config.Worker = domain.RoleOverride{
		Harness: domain.HarnessClaudeCode, AgentConfig: domain.AgentConfig{Model: "claude-sonnet-5-5"},
	}
	return record
}

func holdOf(t *testing.T, h *harness, project domain.ProjectID) *domain.BacklogHold {
	t.Helper()
	hold, err := h.svc.Hold(context.Background(), project)
	if err != nil {
		t.Fatalf("hold %s: %v", project, err)
	}
	return hold
}

func TestTickHoldsOnMemoryPressure(t *testing.T) {
	capacity := &fakeCapacity{memory: true}
	h := heldHarness(t, capacity, claudeProject("p"), claudeProject("q"))
	h.add(t, "p", "one", domain.BacklogNormal)
	h.add(t, "q", "two", domain.BacklogUrgent)
	h.tick(t)
	if got := h.spawner.prompts(); len(got) != 0 {
		t.Fatalf("started %v under critical memory pressure", got)
	}
	for _, project := range []domain.ProjectID{"p", "q"} {
		hold := holdOf(t, h, project)
		if hold == nil || hold.Reason != domain.BacklogHoldMemory || !strings.Contains(hold.Message, "memory") {
			t.Fatalf("hold %s = %+v, want a memory hold", project, hold)
		}
	}

	capacity.memory = false
	h.tick(t)
	if got := h.spawner.prompts(); len(got) != 2 {
		t.Fatalf("started %v after the pressure eased, want both", got)
	}
	if hold := holdOf(t, h, "p"); hold != nil {
		t.Fatalf("hold = %+v after the pressure eased", hold)
	}
}

// A held next task holds the tasks behind it too, in that project only.
func TestTickHoldsWhenNoAccountHasRoom(t *testing.T) {
	resets := t0.Add(48 * time.Hour)
	capacity := &fakeCapacity{full: map[domain.AgentHarness]bool{domain.HarnessClaudeCode: true}, resets: &resets}
	codex := project("other", 10, 10)
	codex.Config.Worker.Harness = domain.HarnessCodex
	h := heldHarness(t, capacity, claudeProject("p"), codex)
	h.add(t, "p", "claude-head", domain.BacklogHigh)
	behind := h.add(t, "p", "codex-behind", domain.BacklogNormal)
	h.store.tasks[behind.ID].Harness = domain.HarnessCodex
	h.add(t, "other", "codex-elsewhere", domain.BacklogNormal)
	h.tick(t)
	if got := h.spawner.prompts(); !slices.Equal(got, []string{"codex-elsewhere"}) {
		t.Fatalf("started %v, want only the other project's task", got)
	}
	hold := holdOf(t, h, "p")
	if hold == nil || hold.Reason != domain.BacklogHoldAccount || hold.Harness != domain.HarnessClaudeCode ||
		hold.ResetsAt == nil || !hold.ResetsAt.Equal(resets) || !strings.Contains(hold.Message, "limit") {
		t.Fatalf("hold = %+v, want a Claude account hold until %s", hold, resets)
	}

	capacity.full = nil
	h.tick(t)
	if got := h.spawner.prompts(); !slices.Equal(got, []string{"codex-elsewhere", "claude-head", "codex-behind"}) {
		t.Fatalf("started %v, want the held queue in its own order", got)
	}
}

func TestHoldIsNotAFailedAttempt(t *testing.T) {
	h := heldHarness(t, &fakeCapacity{memory: true}, claudeProject("p"))
	task := h.add(t, "p", "one", domain.BacklogNormal)
	for range 5 {
		h.tick(t)
		h.now = h.now.Add(time.Hour)
	}
	got, ok, err := h.store.GetBacklogTask(context.Background(), task.ID)
	if err != nil || !ok {
		t.Fatalf("get: %v %v", ok, err)
	}
	if got.Status != domain.BacklogQueued || got.AttemptCount != 0 || got.ClaimCount != 0 || got.ErrorMessage != "" || got.NotBefore != nil {
		t.Fatalf("held task = %+v, want it untouched", got)
	}
}

func TestEnqueueDoesNotStartAHeldTask(t *testing.T) {
	h := heldHarness(t, &fakeCapacity{memory: true}, claudeProject("p"))
	task, position, err := h.svc.Enqueue(context.Background(), EnqueueInput{
		ProjectID: "p", Prompt: "now", Priority: domain.BacklogNormal, CreatedBy: "human", StartIfAvailable: true,
	})
	if err != nil || task.Status != domain.BacklogQueued || position != 1 || len(h.spawner.prompts()) != 0 {
		t.Fatalf("task = %+v position = %d err = %v, want it left queued", task, position, err)
	}
}

// The account is judged for the agent and model the task would run on.
func TestHoldAsksAboutTheTasksOwnAgentAndModel(t *testing.T) {
	for _, test := range []struct {
		name, model, want string
		harness           domain.AgentHarness
	}{
		{name: "the project's worker", want: "claude-code/claude-sonnet-5-5"},
		{name: "its own model", model: "claude-fable-5-2", want: "claude-code/claude-fable-5-2"},
		// The worker's model belongs to the worker's agent.
		{name: "another agent", harness: domain.HarnessCodex, want: "codex/"},
	} {
		capacity := &fakeCapacity{}
		h := heldHarness(t, capacity, claudeProject("p"))
		task := h.add(t, "p", "one", domain.BacklogNormal)
		h.store.tasks[task.ID].Harness, h.store.tasks[task.ID].Model = test.harness, test.model
		holdOf(t, h, "p")
		if !slices.Equal(capacity.asked, []string{test.want}) {
			t.Errorf("%s: asked %v, want %s", test.name, capacity.asked, test.want)
		}
	}
}

func TestNothingQueuedIsNotHeld(t *testing.T) {
	h := heldHarness(t, &fakeCapacity{memory: true}, claudeProject("p"))
	if hold := holdOf(t, h, "p"); hold != nil {
		t.Fatalf("hold = %+v with nothing queued", hold)
	}
}

// limitsCapacity judges a stored limit reading against the scheduler's clock, as
// the account service does with a reading that could not be refreshed.
type limitsCapacity struct {
	limits domain.AgentAccountLimits
	now    *time.Time
}

func (limitsCapacity) MemoryCritical(context.Context) bool { return false }

func (limitsCapacity) DefaultHarness(context.Context, bool) domain.AgentHarness { return "" }

func (c limitsCapacity) AccountFull(context.Context, domain.AgentHarness, string, bool) (bool, *time.Time) {
	resets, full := c.limits.FullUntil(domain.AgentAccountProviderCodex, "", *c.now)
	return full, resets
}

func TestHoldLiftsWhenTheLimitWindowResets(t *testing.T) {
	h := newHarness(t, claudeProject("p"))
	resets := t0.Add(time.Hour)
	h.svc.capacity = limitsCapacity{now: &h.now, limits: domain.AgentAccountLimits{
		ReachedScopes: []string{""},
		Windows:       []domain.AgentAccountLimitWindow{{UsedPercent: 100, ResetsAt: &resets}},
	}}
	h.add(t, "p", "one", domain.BacklogNormal)
	h.tick(t)
	if got := h.spawner.prompts(); len(got) != 0 {
		t.Fatalf("started %v at the limit", got)
	}
	h.now = resets.Add(time.Second)
	h.tick(t)
	if got := h.spawner.prompts(); !slices.Equal(got, []string{"one"}) {
		t.Fatalf("started %v after the reset, want the held task", got)
	}
	if hold := holdOf(t, h, "p"); hold != nil {
		t.Fatalf("hold = %+v after the reset", hold)
	}
}

func TestTickHoldsAProjectWithNoWorkerAgentOnTheAgentSpawnWouldPick(t *testing.T) {
	capacity := &fakeCapacity{preferred: domain.HarnessClaudeCode, full: map[domain.AgentHarness]bool{domain.HarnessClaudeCode: true}}
	record := project("p", 10, 10)
	record.Config.AgentConfig.Model = "claude-sonnet-5-5"
	h := heldHarness(t, capacity, record)
	h.add(t, "p", "one", domain.BacklogNormal)
	h.tick(t)
	if got := h.spawner.prompts(); len(got) != 0 {
		t.Fatalf("started %v on a full account", got)
	}
	hold := holdOf(t, h, "p")
	if hold == nil || hold.Harness != domain.HarnessClaudeCode || !slices.Contains(capacity.asked, "claude-code/claude-sonnet-5-5") {
		t.Fatalf("hold = %+v after asking %v, want a Claude account hold", hold, capacity.asked)
	}
}

func TestTickDoesNotStartATaskBumpedAheadDuringTheCheck(t *testing.T) {
	capacity := &fakeCapacity{full: map[domain.AgentHarness]bool{domain.HarnessClaudeCode: true}}
	h := heldHarness(t, capacity, claudeProject("p"))
	first := h.add(t, "p", "codex-first", domain.BacklogNormal)
	h.store.tasks[first.ID].Harness = domain.HarnessCodex
	var once sync.Once
	capacity.onAsk = func() { once.Do(func() { h.add(t, "p", "claude-urgent", domain.BacklogUrgent) }) }
	h.tick(t)
	if got := h.spawner.prompts(); len(got) != 0 {
		t.Fatalf("started %v without checking its account", got)
	}
}

func TestTickChecksAndStartsATaskBumpedAheadInTheSamePass(t *testing.T) {
	capacity := &fakeCapacity{}
	h := heldHarness(t, capacity, claudeProject("p"))
	h.add(t, "p", "first", domain.BacklogNormal)
	var once sync.Once
	capacity.onAsk = func() { once.Do(func() { h.add(t, "p", "urgent", domain.BacklogUrgent) }) }
	h.tick(t)
	if got := h.spawner.prompts(); !slices.Equal(got, []string{"urgent", "first"}) || len(capacity.asked) != 3 {
		t.Fatalf("started %v after %d checks, want the new head checked first", got, len(capacity.asked))
	}
}
