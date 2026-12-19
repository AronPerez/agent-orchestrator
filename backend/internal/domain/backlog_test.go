package domain_test

import (
	"database/sql"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestParseBacklogPriority(t *testing.T) {
	cases := map[string]domain.BacklogPriority{
		"urgent": domain.BacklogUrgent,
		"high":   domain.BacklogHigh,
		"normal": domain.BacklogNormal,
		"":       domain.BacklogNormal,
		"LOW":    domain.BacklogLow,
		" low ":  domain.BacklogLow,
	}
	for in, want := range cases {
		got, err := domain.ParseBacklogPriority(in)
		if err != nil {
			t.Fatalf("ParseBacklogPriority(%q) error: %v", in, err)
		}
		if got != want {
			t.Fatalf("ParseBacklogPriority(%q) = %d, want %d", in, got, want)
		}
	}
	if _, err := domain.ParseBacklogPriority("p9"); err == nil {
		t.Fatal("ParseBacklogPriority(p9) accepted an unknown band")
	}
}

func TestBacklogPriorityString(t *testing.T) {
	want := []string{"urgent", "high", "normal", "low"}
	for i, name := range want {
		if got := domain.BacklogPriority(i).String(); got != name {
			t.Fatalf("BacklogPriority(%d).String() = %q, want %q", i, got, name)
		}
	}
	if domain.BacklogPriority(7).Valid() {
		t.Fatal("priority 7 reported valid")
	}
}

func TestBacklogTaskStatusTerminal(t *testing.T) {
	dataDir := t.TempDir()
	store := sqlitetest.MustOpenAt(t, dataDir)
	ctx := t.Context()
	if err := store.UpsertProject(ctx, domain.ProjectRecord{ID: "demo", Path: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "ao.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	final := []domain.BacklogTaskStatus{domain.BacklogFinished, domain.BacklogFailed, domain.BacklogRemoved, domain.BacklogExpired}
	active := []domain.BacklogTaskStatus{domain.BacklogQueued, domain.BacklogStarting, domain.BacklogRunning}
	for _, status := range append(slices.Clone(final), active...) {
		if _, err := store.EnqueueBacklogTask(ctx, domain.BacklogTask{
			ID: domain.BacklogTaskID(status), ProjectID: "demo", CreatedBy: "human", CreatedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, "UPDATE backlog_tasks SET status = ? WHERE id = ?", string(status), string(status)); err != nil {
			t.Fatal(err)
		}
	}
	for _, status := range append(slices.Clone(final), active...) {
		t.Run(string(status), func(t *testing.T) {
			tasks, err := store.ListBacklogTasks(ctx, domain.BacklogFilter{Status: &status})
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(final, status) {
				if len(tasks) != 0 {
					t.Fatalf("%s should be terminal: active list = %+v", status, tasks)
				}
			} else if len(tasks) != 1 || tasks[0].Status != status {
				t.Fatalf("%s should not be terminal: active list = %+v", status, tasks)
			}
			history, err := store.ListBacklogTasks(ctx, domain.BacklogFilter{Status: &status, IncludeHistory: true})
			if err != nil || len(history) != 1 || history[0].Status != status {
				t.Fatalf("%s history = %+v, %v; want stored status", status, history, err)
			}
		})
	}
	tasks, err := store.ListBacklogTasks(ctx, domain.BacklogFilter{})
	if err != nil || len(tasks) != len(active) {
		t.Fatalf("default list = %+v, %v; want all three active statuses", tasks, err)
	}
	history, err := store.ListBacklogTasks(ctx, domain.BacklogFilter{IncludeHistory: true})
	if err != nil || len(history) != len(final)+len(active) {
		t.Fatalf("history = %+v, %v; want all seven statuses", history, err)
	}
}

func TestProjectConfigConcurrencyKeepsEmptyConfigEmpty(t *testing.T) {
	// An empty project config is stored as SQL NULL; the backlog's defaults are
	// applied where the limit is used, not written into the config.
	if (domain.ProjectConfig{}).WithDefaults().Concurrency != (domain.AutomatedSessionLimits{}) {
		t.Fatal("WithDefaults wrote concurrency into an empty config")
	}
	got := domain.ProjectConfig{}.Concurrency.WithDefaults()
	if got.MaxConcurrent != 3 || got.MaxStartsPerPass != 2 {
		t.Fatalf("concurrency defaults = %+v, want 3/2", got)
	}
}

func TestProjectConfigConcurrencyValidate(t *testing.T) {
	cfg := domain.ProjectConfig{Concurrency: domain.AutomatedSessionLimits{MaxConcurrent: 101}}
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "concurrency") {
		t.Fatalf("Validate() = %v, want a concurrency error", err)
	}
	ok := domain.ProjectConfig{Concurrency: domain.AutomatedSessionLimits{MaxConcurrent: 5, MaxStartsPerPass: 1}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("Validate() rejected a valid concurrency: %v", err)
	}
}
