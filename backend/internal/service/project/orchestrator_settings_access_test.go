package project_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/project"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

const restrictedCode = "ORCHESTRATOR_SETTINGS_RESTRICTED"

// settingsFixture is one project with its orchestrator, the sessions around it,
// and the mode the service reads.
type settingsFixture struct {
	t       *testing.T
	store   *sqlite.Store
	service *project.Service
	mode    domain.OrchestratorMode
	modeErr error
	// callers maps who calls to the context their request carries.
	callers map[string]context.Context
}

func baseSettings() domain.ProjectConfig {
	return domain.ProjectConfig{
		AgentRules:        "worker rules",
		OrchestratorRules: "orchestrator rules",
		Routines: []domain.OrchestratorRoutine{{
			ID: "rt_base", Name: "Base", Schedule: "0 9 * * *", Instruction: "look",
			CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		}},
	}
}

func baseIdentity() domain.OrchestratorIdentity {
	return domain.OrchestratorIdentity{
		Name: "Web lead", Color: domain.OrchestratorDefaultColors[0],
		Objective: "Keep the site fast", ObjectiveRules: "Check each day",
	}
}

func newSettingsFixture(t *testing.T) *settingsFixture {
	t.Helper()
	f := &settingsFixture{t: t, store: sqlitetest.MustOpen(t), mode: domain.OrchestratorModeV2}
	ctx := context.Background()
	for _, id := range []string{"web", "api"} {
		if err := f.store.UpsertProject(ctx, domain.ProjectRecord{
			ID: id, Path: filepath.Join(t.TempDir(), id), DisplayName: id, RegisteredAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	f.reset()
	session := func(projectID domain.ProjectID, kind domain.SessionKind, parent domain.SessionID, ended bool) context.Context {
		now := time.Now().UTC()
		rec, err := f.store.CreateSession(ctx, domain.SessionRecord{
			ProjectID: projectID, Kind: kind, ParentSessionID: parent, IsTerminated: ended,
			Harness: domain.HarnessClaudeCode, CreatedAt: now, UpdatedAt: now,
		})
		if err != nil {
			t.Fatal(err)
		}
		return caller.With(ctx, string(rec.ID))
	}
	ended := session("web", domain.KindOrchestrator, "", true)
	own := session("web", domain.KindOrchestrator, "", false)
	f.callers = map[string]context.Context{
		"user":                         ctx,
		"project orchestrator":         own,
		"ended orchestrator":           ended,
		"worker":                       session("web", domain.KindWorker, "", false),
		"routine worker":               session("web", domain.KindWorker, domain.SessionID(caller.From(own)), false),
		"orchestrator's subagent":      session("web", domain.KindSubagent, domain.SessionID(caller.From(own)), false),
		"another project orchestrator": session("api", domain.KindOrchestrator, "", false),
		"unknown session":              caller.With(ctx, "web-999"),
	}
	f.service = project.NewWithDeps(project.Deps{Store: f.store, OrchestratorMode: func(context.Context) (domain.OrchestratorMode, error) {
		return f.mode, f.modeErr
	}})
	return f
}

// reset puts the project's settings back to the base ones.
func (f *settingsFixture) reset() {
	f.t.Helper()
	ctx := context.Background()
	identity := baseIdentity()
	if _, err := f.store.SetProjectIdentity(ctx, "web", domain.OrchestratorIdentityEdit{
		Name: &identity.Name, Color: &identity.Color, Objective: &identity.Objective, ObjectiveRules: &identity.ObjectiveRules,
		PRWatch: &identity.PRWatch, SetUp: &identity.SetUp,
	}); err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.store.ReplaceProjectConfig(ctx, "web", baseSettings()); err != nil {
		f.t.Fatal(err)
	}
}

func (f *settingsFixture) stored() string {
	f.t.Helper()
	row, ok, err := f.store.GetProject(context.Background(), "web")
	if err != nil || !ok {
		f.t.Fatalf("get project: %v %v", ok, err)
	}
	data, err := json.Marshal(row.Config)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(data)
}

type settingsWrite func(context.Context) error

func hasCode(err error, code string) bool {
	var refused *apierr.Error
	return errors.As(err, &refused) && refused.Code == code
}

func (f *settingsFixture) setConfig(edit func(*domain.ProjectConfig)) settingsWrite {
	return func(ctx context.Context) error {
		cfg := baseSettings()
		edit(&cfg)
		_, err := f.service.SetConfig(ctx, "web", project.SetConfigInput{Config: cfg})
		return err
	}
}

func (f *settingsFixture) updateSettings(edit func(*domain.ProjectConfig)) settingsWrite {
	return func(ctx context.Context) error {
		cfg := baseSettings()
		edit(&cfg)
		_, err := f.service.UpdateSettings(ctx, "web", project.UpdateSettingsInput{DisplayName: "web", Config: cfg})
		return err
	}
}

func (f *settingsFixture) setInstructions(in project.SetInstructionsInput) settingsWrite {
	return func(ctx context.Context) error {
		_, err := f.service.SetInstructions(ctx, "web", in)
		return err
	}
}

func (f *settingsFixture) setIdentity(in project.SetIdentityInput) settingsWrite {
	return func(ctx context.Context) error {
		_, err := f.service.SetIdentity(ctx, "web", in)
		return err
	}
}

func (f *settingsFixture) setRoutinePaused(paused bool) settingsWrite {
	return func(ctx context.Context) error {
		_, err := f.service.SetRoutinePaused(ctx, "web", "rt_base", paused)
		return err
	}
}

// changes are writes that each change one protected setting.
func (f *settingsFixture) changes() map[string]settingsWrite {
	text := func(s string) *string { return &s }
	yes := true
	out := map[string]settingsWrite{
		"instructions: worker rules":       f.setInstructions(project.SetInstructionsInput{AgentRules: text("new")}),
		"instructions: orchestrator rules": f.setInstructions(project.SetInstructionsInput{OrchestratorRules: text("new")}),
		"instructions: cleared":            f.setInstructions(project.SetInstructionsInput{OrchestratorRules: text(" ")}),
		"identity: name":                   f.setIdentity(project.SetIdentityInput{Name: text("Other")}),
		"identity: color":                  f.setIdentity(project.SetIdentityInput{Color: text(domain.OrchestratorDefaultColors[1])}),
		"identity: objective":              f.setIdentity(project.SetIdentityInput{Objective: text("Ship weekly")}),
		"identity: objective rules":        f.setIdentity(project.SetIdentityInput{ObjectiveRules: text("Check twice")}),
		"identity: PR watch":               f.setIdentity(project.SetIdentityInput{PRWatch: &yes}),
		"identity: set up":                 f.setIdentity(project.SetIdentityInput{SetUp: &yes}),
		"identity: morning brief":          f.setIdentity(project.SetIdentityInput{MorningBrief: &yes}),
		"routine pause":                    f.setRoutinePaused(true),
	}
	configs := map[string]func(*domain.ProjectConfig){
		"worker rules":            func(c *domain.ProjectConfig) { c.AgentRules = "new" },
		"worker rules file":       func(c *domain.ProjectConfig) { c.AgentRulesFile = "docs/worker.md" },
		"orchestrator rules":      func(c *domain.ProjectConfig) { c.OrchestratorRules = "new" },
		"orchestrator rules file": func(c *domain.ProjectConfig) { c.OrchestratorRulesFile = "docs/orchestrator.md" },
		"orchestrator prompt":     func(c *domain.ProjectConfig) { c.OrchestratorPrompt = "new" },
		"autonomy mode":           func(c *domain.ProjectConfig) { c.Autonomy.Mode = domain.AutonomyOn },
		"reserved decisions": func(c *domain.ProjectConfig) {
			c.Autonomy.Reserved, c.Autonomy.ReservedExplicit = []domain.DecisionKindID{}, true
		},
		"routine added": func(c *domain.ProjectConfig) {
			c.Routines = append(c.Routines, domain.OrchestratorRoutine{ID: "rt_more", Name: "More", Schedule: "0 10 * * *", Instruction: "look"})
		},
		"routine removed": func(c *domain.ProjectConfig) { c.Routines = nil },
		"routine edited":  func(c *domain.ProjectConfig) { c.Routines[0].Schedule = "*/15 * * * *" },
		"paused":          func(c *domain.ProjectConfig) { c.Paused = true },
	}
	for name, edit := range configs {
		out["config: "+name] = f.setConfig(edit)
	}
	out["settings: orchestrator rules"] = f.updateSettings(configs["orchestrator rules"])
	out["settings: routine added"] = f.updateSettings(configs["routine added"])
	return out
}

func TestManager_ProjectSettingsChangesByCallerRouteAndMode(t *testing.T) {
	f := newSettingsFixture(t)
	modes := []struct {
		name string
		mode domain.OrchestratorMode
		err  error
		// code is what a caller is refused with, "" when it may make the change.
		code func(who string) string
	}{
		{name: "V1", mode: domain.OrchestratorModeV1, code: func(string) string { return "" }},
		{name: "V2", mode: domain.OrchestratorModeV2, code: func(who string) string {
			if who == "user" || who == "project orchestrator" {
				return ""
			}
			return restrictedCode
		}},
		{name: "unreadable mode", mode: domain.OrchestratorModeV2, err: errors.New("settings unavailable"), code: func(who string) string {
			if who == "user" {
				return ""
			}
			return "ORCHESTRATOR_MODE_UNREADABLE"
		}},
	}
	changes := f.changes()
	for _, mode := range modes {
		for who, ctx := range f.callers {
			for name, write := range changes {
				f.mode, f.modeErr = mode.mode, mode.err
				f.reset()
				before := f.stored()
				err := write(ctx)
				label := mode.name + ", " + who + ", " + name
				if code := mode.code(who); code != "" {
					if !hasCode(err, code) {
						t.Errorf("%s: error = %v, want %s", label, err, code)
					}
					if after := f.stored(); after != before {
						t.Errorf("%s: stored settings changed to %s", label, after)
					}
					continue
				}
				if err != nil {
					t.Errorf("%s: %v", label, err)
				} else if f.stored() == before {
					t.Errorf("%s: nothing was saved", label)
				}
			}
		}
	}
}

func TestManager_SavingUnchangedProjectSettingsWorksForAnyAgentInV2(t *testing.T) {
	f := newSettingsFixture(t)
	text := func(s string) *string { return &s }
	no := false
	base, identity := baseSettings(), baseIdentity()
	writes := map[string]settingsWrite{
		"config":   f.setConfig(func(*domain.ProjectConfig) {}),
		"settings": f.updateSettings(func(*domain.ProjectConfig) {}),
		"config with another setting changed": f.setConfig(func(c *domain.ProjectConfig) {
			c.DoneReports = domain.DoneReportsLog
		}),
		"config with empty lists for none": f.setConfig(func(c *domain.ProjectConfig) { c.Symlinks = []string{} }),
		"instructions":                     f.setInstructions(project.SetInstructionsInput{AgentRules: &base.AgentRules, OrchestratorRules: &base.OrchestratorRules}),
		"identity": f.setIdentity(project.SetIdentityInput{
			Name: &identity.Name, Color: &identity.Color, Objective: &identity.Objective, ObjectiveRules: &identity.ObjectiveRules,
			PRWatch: &no, SetUp: &no, MorningBrief: &no,
		}),
		"identity with spaces around": f.setIdentity(project.SetIdentityInput{Name: text(" Web lead ")}),
		"routine already running":     f.setRoutinePaused(false),
	}
	for name, write := range writes {
		f.reset()
		if err := write(f.callers["worker"]); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestManager_ProjectOrchestratorChangesItsInstructionsInV1AndV2(t *testing.T) {
	f := newSettingsFixture(t)
	for _, mode := range []domain.OrchestratorMode{domain.OrchestratorModeV1, domain.OrchestratorModeV2} {
		f.mode = mode
		f.reset()
		rules := "asked for by the user in " + string(mode)
		got, err := f.service.SetInstructions(f.callers["project orchestrator"], "web", project.SetInstructionsInput{OrchestratorRules: &rules, AgentRules: &rules})
		if err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		if got.Config.OrchestratorRules != rules || got.Config.AgentRules != rules {
			t.Fatalf("%s: saved %+v", mode, got.Config)
		}
	}
}

func TestManager_TurningOrchestratorV2OffKeepsProjectSettingsAndOpensThemToAgents(t *testing.T) {
	f := newSettingsFixture(t)
	before := f.stored()
	rules := "from a worker"
	in := project.SetInstructionsInput{OrchestratorRules: &rules}
	_, err := f.service.SetInstructions(f.callers["worker"], "web", in)
	wantCode(t, err, restrictedCode)
	f.mode = domain.OrchestratorModeV1
	if after := f.stored(); after != before {
		t.Fatalf("settings after V2 was turned off = %s, want %s", after, before)
	}
	if _, err := f.service.SetInstructions(f.callers["worker"], "web", in); err != nil {
		t.Fatalf("worker in V1: %v", err)
	}
}

// Moving a project saves its tracker intake by itself, through the same settings write.
func TestManager_TrackerIntakeSaveByAWorkerInV2KeepsRulesAndRoutines(t *testing.T) {
	f := newSettingsFixture(t)
	want := baseSettings()
	intake := domain.TrackerIntakeConfig{Enabled: true, Provider: domain.TrackerProviderGitHub, Assignee: "octocat"}
	if err := f.service.SetTrackerIntake(f.callers["worker"], "web", intake); err != nil {
		t.Fatal(err)
	}
	row, _, err := f.store.GetProject(context.Background(), "web")
	if err != nil {
		t.Fatal(err)
	}
	if !row.Config.TrackerIntake.Enabled || row.Config.AgentRules != want.AgentRules ||
		row.Config.OrchestratorRules != want.OrchestratorRules || len(row.Config.Routines) != 1 {
		t.Fatalf("stored = %+v", row.Config)
	}
}
