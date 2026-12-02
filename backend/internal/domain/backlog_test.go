package domain

import (
	"strings"
	"testing"
)

func TestParseBacklogPriority(t *testing.T) {
	cases := map[string]BacklogPriority{
		"urgent": BacklogUrgent,
		"high":   BacklogHigh,
		"normal": BacklogNormal,
		"":       BacklogNormal,
		"LOW":    BacklogLow,
		" low ":  BacklogLow,
	}
	for in, want := range cases {
		got, err := ParseBacklogPriority(in)
		if err != nil {
			t.Fatalf("ParseBacklogPriority(%q) error: %v", in, err)
		}
		if got != want {
			t.Fatalf("ParseBacklogPriority(%q) = %d, want %d", in, got, want)
		}
	}
	if _, err := ParseBacklogPriority("p9"); err == nil {
		t.Fatal("ParseBacklogPriority(p9) accepted an unknown band")
	}
}

func TestBacklogPriorityString(t *testing.T) {
	want := []string{"urgent", "high", "normal", "low"}
	for i, name := range want {
		if got := BacklogPriority(i).String(); got != name {
			t.Fatalf("BacklogPriority(%d).String() = %q, want %q", i, got, name)
		}
	}
	if BacklogPriority(7).Valid() {
		t.Fatal("priority 7 reported valid")
	}
}

func TestBacklogTaskStatusTerminal(t *testing.T) {
	for _, s := range []BacklogTaskStatus{BacklogFinished, BacklogFailed, BacklogRemoved, BacklogExpired} {
		if !s.Terminal() {
			t.Fatalf("%s should be terminal", s)
		}
	}
	for _, s := range []BacklogTaskStatus{BacklogQueued, BacklogStarting, BacklogRunning} {
		if s.Terminal() {
			t.Fatalf("%s should not be terminal", s)
		}
	}
}

func TestProjectConfigBacklogLimitsKeepEmptyConfigEmpty(t *testing.T) {
	// An empty project config is stored as SQL NULL; the backlog's defaults are
	// applied where the limit is used, not written into the config.
	if (ProjectConfig{}).WithDefaults().Backlog.Limits != (AutomatedSessionLimits{}) {
		t.Fatal("WithDefaults wrote backlog limits into an empty config")
	}
	got := ProjectConfig{}.Backlog.Limits.WithDefaults()
	if got.MaxConcurrent != 3 || got.MaxStartsPerPass != 2 {
		t.Fatalf("backlog limit defaults = %+v, want 3/2", got)
	}
}

func TestProjectConfigBacklogValidate(t *testing.T) {
	cfg := ProjectConfig{Backlog: BacklogConfig{Limits: AutomatedSessionLimits{MaxConcurrent: 101}}}
	err := cfg.Validate()
	if err == nil || !strings.Contains(err.Error(), "backlog.limits") {
		t.Fatalf("Validate() = %v, want a backlog.limits error", err)
	}
	ok := ProjectConfig{Backlog: BacklogConfig{Limits: AutomatedSessionLimits{MaxConcurrent: 5, MaxStartsPerPass: 1}}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("Validate() rejected a valid backlog limit: %v", err)
	}
}
