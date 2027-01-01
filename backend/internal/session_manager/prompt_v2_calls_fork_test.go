package sessionmanager

import (
	"context"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/localshell"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/pkg/orchestratorv2"
)

const usersPrompt = "Deploy on Fridays only, and keep your project's board tidy."

func TestV2OrchestratorRaisesCallsAndQueuesTheWorkItStarts(t *testing.T) {
	v2 := orchestratorV2SystemPrompt(promptProject{ID: "mer", Name: "Mercury"})
	for _, want := range []string{
		"Every question for the human", "ao decision raise",
		"Only unasked work adds `--queue-if-full`.",
		"Queued: `ao task ls --orchestrator mer`; keep no other list.",
		"While you are paused, only messages wake you;",
	} {
		if !strings.Contains(v2, want) {
			t.Errorf("V2 prompt is missing %q", want)
		}
	}
	for _, unwanted := range []string{"Merge it?", "Build the color picker?", "Other questions go in plain text", "ask with your ask-the-user question tool", "Only the question card"} {
		if strings.Contains(v2, unwanted) {
			t.Errorf("V2 prompt still shows the choice %q asked in chat", unwanted)
		}
	}
}

func TestLocalHumanQuestionRouting(t *testing.T) {
	objective := orchestratorv2.ObjectiveReview(orchestratorv2.ObjectiveReviewInput{ID: "mer", Objective: "Keep CI green"})
	if !strings.Contains(objective, "through the decision ledger") || strings.Contains(objective, "ask-the-user question tool") {
		t.Errorf("objective change routes a question outside the decision ledger:\n%s", objective)
	}
	for name, cfg := range map[string]systemPromptConfig{
		"manager":     {Role: sessionPromptRoleOrchestrator, V2: true},
		"chat worker": {Role: sessionPromptRoleWorker, V2: true, Chat: true, OrchestratorSessionID: "mer-1"},
		"user task":   {Role: sessionPromptRoleWorker, V2: true, Chat: true, StartedByUser: true},
		"child":       {Role: sessionPromptRoleWorker, V2: true, ParentSessionID: "mer-2"},
		"terminal":    {Role: sessionPromptRoleWorker, OrchestratorSessionID: "mer-1"},
	} {
		prompt := buildSystemPromptText(cfg)
		for _, want := range []string{"clarification and diagnostics", "Something else", "ao decision search", "ao decision raise", "decision_search", "decision_raise", "Never answer for the human", "Never duplicate an open card the human can see or will receive automatically"} {
			if !strings.Contains(prompt, want) {
				t.Errorf("%s missing %q", name, want)
			}
		}
		for _, stale := range []string{"ask-the-user question tool", "give results and questions to them in your reply", "ask_user's context field"} {
			if strings.Contains(prompt, stale) {
				t.Errorf("%s still directs questions to %q", name, stale)
			}
		}
	}
}

func TestV2OrchestratorKeepsTheUsersPromptUnderItsOwnHeading(t *testing.T) {
	cfg := systemPromptConfig{
		Role: sessionPromptRoleOrchestrator, V2: true, Project: promptProject{ID: "mer", Name: "Mercury"},
		Identity: "name: Mercury", OrchestratorRules: "Be brief.",
	}
	const heading = "## Your User's Orchestrator Prompt\n"
	if got := buildSystemPromptText(cfg); strings.Contains(got, heading) {
		t.Errorf("a heading for no prompt:\n%s", got)
	}
	cfg.OrchestratorOverride = "  " + usersPrompt + "\n"
	got := buildSystemPromptText(cfg)
	// The user's words stay as they wrote them: V2 does not rename "project" in them.
	want := []string{"## Your Role: Orchestrator", "## Your Identity", heading + usersPrompt + "\n\n## Your Rules\nBe brief."}
	last := -1
	for _, part := range want {
		at := strings.Index(got, part)
		if at <= last {
			t.Fatalf("%q is missing or out of order in:\n%s", part, got)
		}
		last = at
	}
}

func TestV1PromptIsByteForByteTheSameButForTheUsersPrompt(t *testing.T) {
	project := promptProject{ID: "mer", Name: "Mercury"}
	cfg := systemPromptConfig{Role: sessionPromptRoleOrchestrator, Project: project, OrchestratorRules: "Be brief."}
	builtIn := buildSystemPromptText(cfg)
	cfg.OrchestratorOverride = usersPrompt
	own := buildSystemPromptText(cfg)
	rest, ok := strings.CutPrefix(builtIn, orchestratorSystemPrompt(project))
	if !ok {
		t.Fatalf("V1 no longer starts with its built-in prompt:\n%s", builtIn)
	}
	if own != usersPrompt+rest {
		t.Fatalf("in V1 the user's prompt must replace the built-in one and change nothing else:\n%s", own)
	}
}

func TestTurningV2OnAndOffKeepsTheV1PromptAndTheUsersPrompt(t *testing.T) {
	mode := domain.OrchestratorModeV1
	mgr := v2ScopeManager(t, mode)
	mgr.SetOrchestratorMode(modeSetting(&mode))
	store := mgr.store.(*fakeStore)
	project := store.projects["mer"]
	project.Config.OrchestratorPrompt = usersPrompt
	store.projects["mer"] = project
	build := func() string {
		t.Helper()
		got, err := mgr.buildSystemPrompt(context.Background(), domain.KindOrchestrator, chatTestProject, "mer-orchestrator", "", true)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	before := build()
	mode = domain.OrchestratorModeV2
	on := build()
	mode = domain.OrchestratorModeV1
	after := build()

	if !strings.Contains(on, "## Your Role: Orchestrator") || !strings.Contains(on, "## Your User's Orchestrator Prompt\n"+usersPrompt) {
		t.Errorf("V2 should carry its own role and the user's prompt under its heading:\n%s", on)
	}
	if got := strings.Count(on, "Deploy on Fridays"); got != 1 {
		t.Errorf("V2 states the user's prompt %d times, want once:\n%s", got, on)
	}
	if after != before {
		t.Errorf("turning V2 off again did not give back the same V1 prompt:\n%s", after)
	}
	if !strings.HasPrefix(after, usersPrompt) {
		t.Errorf("V1 no longer runs on the user's prompt:\n%s", after)
	}
	if got := store.projects["mer"].Config.OrchestratorPrompt; got != usersPrompt {
		t.Errorf("the user's setting changed to %q", got)
	}
}

func decisionSection(t *testing.T, cfg systemPromptConfig) string {
	t.Helper()
	cfg.Project = promptProject{ID: "mer", Name: "Mercury", Repo: "o/r"}
	_, section, found := strings.Cut(buildSystemPromptText(cfg), "## Decisions for the Human")
	section, _, ended := strings.Cut(section, "Never put secrets, credentials or personal data in a call.")
	if !found || !ended {
		t.Fatal("no decisions section")
	}
	return section
}

func TestV2WorkersHandOffCallsWithTheReportsTheyHave(t *testing.T) {
	const (
		blocked  = "run `ao report --blocked --note \"Blocked by <call-link>; resume this session when it is answered\"`"
		send     = "`ao send --session mer-1 --message \"Decision call resolved: <call-link>; resume sessions blocked by it\"`"
		nextTurn = "`ao report --waiting --note \"Decision call resolved: <call-link>; resume sessions blocked by it\"`"
	)
	worker := systemPromptConfig{Role: sessionPromptRoleWorker, V2: true, OrchestratorSessionID: "mer-1"}
	own := worker
	own.StartedByUser = true
	for name, tc := range map[string]struct {
		cfg           systemPromptConfig
		want, without []string
	}{
		// Only a message wakes the orchestrator: --waiting does not, and no other state is true of this worker.
		"a worker the orchestrator started": {worker, []string{blocked, send}, []string{"needs-input", "--checkpoint", "--waiting"}},
		// A task the user started never messages the orchestrator unasked.
		"a task the user started": {own, []string{blocked, nextTurn}, []string{"needs-input", "--checkpoint", "ao send"}},
	} {
		got := decisionSection(t, tc.cfg)
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("%s: missing %q in:%s", name, want, got)
			}
		}
		for _, unwanted := range tc.without {
			if strings.Contains(got, unwanted) {
				t.Errorf("%s: says %q in:%s", name, unwanted, got)
			}
		}
	}
}

// A worker started by another worker reports to it with every state, in V2 as in V1.
func TestV2WorkerOfAWorkerKeepsTheHandoffItsReportsHave(t *testing.T) {
	cfg := systemPromptConfig{Role: sessionPromptRoleWorker, OrchestratorSessionID: "mer-1", ParentSessionID: "mer-2"}
	v1 := decisionSection(t, cfg)
	cfg.V2 = true
	got := decisionSection(t, cfg)
	for _, want := range []string{"needs-input call-link handoff", "`ao report --checkpoint --note \"Decision call resolved:"} {
		if !strings.Contains(v1, want) {
			t.Errorf("V1 handoff lost %q", want)
		}
		if !strings.Contains(got, want) {
			t.Errorf("V2 handoff is missing %q in:%s", want, got)
		}
	}
}

func TestTheCommandPolicyAllowsEveryCommandTheV2TextNames(t *testing.T) {
	guide, err := os.ReadFile("../skillassets/using-ao/orchestrator-v2.md")
	if err != nil {
		t.Fatal(err)
	}
	prompt := buildSystemPromptText(systemPromptConfig{
		Role: sessionPromptRoleOrchestrator, V2: true,
		Project: promptProject{ID: "mer", Name: "Mercury", Autonomy: domain.AutonomyConfig{Mode: domain.AutonomyOn}},
	})
	// The guide's table escapes its pipes.
	text := prompt + "\n" + orchestratorv2.LocalWakeEnding + "\n" + strings.ReplaceAll(string(guide), `\|`, "|")
	named := map[string]bool{}
	for _, span := range regexp.MustCompile("`(ao [^`\n]+)`").FindAllStringSubmatch(text, -1) {
		if strings.HasPrefix(span[1], "ao <") {
			continue // any command, as in ao <command> --help
		}
		for _, command := range spelledOut(span[1]) {
			named[command] = true
			if reason := (localshell.Policy("", "")).Command(command, ""); reason != "" {
				t.Errorf("the text names %q, which is refused: %s", command, reason)
			}
		}
	}
	// Proof that the commands this text depends on were among those checked.
	commands := slices.Collect(maps.Keys(named))
	for _, want := range []string{"ao task ls", "ao task bump", "ao task rm", "ao spawn --queue-if-full", "ao decision raise", "ao decision decide"} {
		if !slices.ContainsFunc(commands, func(command string) bool { return strings.HasPrefix(command, want) }) {
			t.Errorf("the V2 text no longer names %q", want)
		}
	}
}

var commandPlaceholder = regexp.MustCompile(`<[^<>]*>`)

// spelledOut turns a command as the text writes it into commands a shell could run: each placeholder gets a value,
// and a choice of words such as add|list becomes one command each.
func spelledOut(command string) []string {
	command = commandPlaceholder.ReplaceAllString(command, "x")
	for _, field := range strings.Fields(command) {
		if !strings.Contains(field, "|") {
			continue
		}
		var commands []string
		for _, choice := range strings.Split(field, "|") {
			commands = append(commands, spelledOut(strings.Replace(command, field, choice, 1))...)
		}
		return commands
	}
	return []string{command}
}
