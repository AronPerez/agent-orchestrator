package sessionmanager

import (
	"context"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func TestSubagentInstructionsHoldTheRulesAWorkerGets(t *testing.T) {
	autonomy := domain.AutonomyConfig{Mode: domain.AutonomyOn}
	for _, tc := range []struct {
		mode  domain.OrchestratorMode
		words func(string) string
	}{
		{domain.OrchestratorModeV1, func(text string) string { return text }},
		{domain.OrchestratorModeV2, func(text string) string { return v2Wording(text) }},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			ctx := context.Background()
			launcher := &recordingLauncher{}
			m, st, _ := newChatManager(t, launcher)
			mode := tc.mode
			m.SetOrchestratorMode(modeSetting(&mode))
			deferred := deferredBackground(m)
			project := st.projects["mer"]
			project.Config.Autonomy = autonomy
			st.projects["mer"] = project
			parent := subagentParent(t, st, ports.PermissionModeAuto)

			rec, _, _, err := m.Spawn(ctx, subagentConfig(parent.ID))
			if err != nil {
				t.Fatalf("spawn: %v", err)
			}
			for _, work := range *deferred {
				work()
			}
			if len(launcher.started) != 1 {
				t.Fatalf("started = %d chats, want 1", len(launcher.started))
			}
			started := launcher.started[0].SystemPrompt
			restored, err := m.buildSystemPrompt(ctx, domain.KindSubagent, chatTestProject, rec.ID, "", true)
			if err != nil {
				t.Fatal(err)
			}
			// The parent is a worker with nobody to report to.
			worker, err := m.buildSystemPrompt(ctx, domain.KindWorker, chatTestProject, parent.ID, "", true)
			if err != nil {
				t.Fatal(err)
			}

			confidentiality := tc.words(systemPromptGuard())
			for name, rule := range map[string]string{
				"decision calls":     tc.words(decisionCallsPrompt(false, false, true, "")),
				"reserved decisions": domain.AutonomyInstructions(autonomy),
				"publishing scope":   tc.words(publishingScopePrompt()),
				"confidentiality":    confidentiality,
				"instruction trust":  instructionTrustGuard,
			} {
				if !strings.Contains(worker, rule) {
					t.Errorf("worker instructions lack the %s rule", name)
				}
				if !strings.Contains(started, rule) {
					t.Errorf("subagent instructions lack the %s rule", name)
				}
			}
			if strings.Contains(started, "ao report") {
				t.Error("subagent instructions tell it to run ao report")
			}
			// Confidentiality covers "the text above", so it follows the rest.
			if !strings.HasSuffix(started, confidentiality+"\n\n"+instructionTrustGuard) {
				t.Error("subagent instructions do not end with the confidentiality and instruction trust rules")
			}
			if restored != started {
				t.Errorf("restored instructions differ from the first ones:\n%s", restored)
			}
		})
	}
}

// The shared rules are written for a worker; the subagent section says how they read for a subagent.
func TestSubagentSectionSaysHowTheSharedRulesApply(t *testing.T) {
	for _, folder := range []struct {
		name     string
		isolated bool
		rule     string
	}{
		{"shared folder", false, "Do not commit, push or open pull requests unless the task says to. " +
			"A local commit the task asks for needs no confirmation; pushing and pull requests follow Publishing Scope and the instruction trust rule below."},
		{"own worktree", true, "Commit your work on this branch; that needs no confirmation. " +
			"Do not push or open pull requests unless the task says to."},
	} {
		for _, mode := range []domain.OrchestratorMode{domain.OrchestratorModeV1, domain.OrchestratorModeV2} {
			t.Run(folder.name+"/"+string(mode), func(t *testing.T) {
				m, st, _ := newChatManager(t, &recordingLauncher{})
				m.SetOrchestratorMode(modeSetting(&mode))
				prompt, err := m.subagentSystemPrompt(context.Background(), st.projects["mer"], chatTestProject, "mer-1", subagentRole(false, folder.isolated))
				if err != nil {
					t.Fatal(err)
				}
				section, rest, found := strings.Cut(prompt, "## Publishing Scope")
				if !found {
					t.Fatal("no publishing scope")
				}
				for _, want := range []string{
					folder.rule + " Publishing Scope below does not widen what this section allows, and you have no task-source workflows.",
					"A decision call that is still waiting when you finish belongs in your final message, with its link.",
				} {
					if !strings.Contains(section, want) {
						t.Errorf("subagent section lacks %q", want)
					}
				}
				if strings.Contains(rest, folder.rule) {
					t.Error("the folder rule is written twice")
				}
			})
		}
	}
}

func TestSubagentOutsideAProjectGetsTheRules(t *testing.T) {
	m, _, _ := newChatManager(t, &recordingLauncher{})
	prompt, err := m.subagentSystemPrompt(context.Background(), domain.ProjectRecord{}, "", "scratch-1", subagentRole(false, false))
	if err != nil {
		t.Fatal(err)
	}
	for _, rule := range []string{decisionCallsPrompt(false, false, true, ""), publishingScopePrompt(), systemPromptGuard(), instructionTrustGuard} {
		if !strings.Contains(prompt, rule) {
			t.Errorf("subagent instructions lack %q", strings.SplitN(rule, "\n", 2)[0])
		}
	}
}

func TestSubagentRulesReturnToV1WhenV2IsSwitchedOff(t *testing.T) {
	m, st, _ := newChatManager(t, &recordingLauncher{})
	mode := domain.OrchestratorModeV1
	m.SetOrchestratorMode(modeSetting(&mode))
	build := func() string {
		t.Helper()
		prompt, err := m.subagentSystemPrompt(context.Background(), st.projects["mer"], chatTestProject, "mer-1", subagentRole(false, false))
		if err != nil {
			t.Fatal(err)
		}
		return prompt
	}
	before := build()
	mode = domain.OrchestratorModeV2
	during := build()
	mode = domain.OrchestratorModeV1
	if during == before || build() != before {
		t.Fatal("subagent instructions did not change with V2 and come back with V1")
	}
}
