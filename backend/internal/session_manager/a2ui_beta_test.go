package sessionmanager

import (
	"context"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func newA2UITestManager(t *testing.T) (*Manager, *fakeStore, string) {
	t.Helper()
	st := newFakeStore()
	dataDir := t.TempDir()
	return New(Deps{
		Runtime: &fakeRuntime{}, Agents: singleAgent{agent: &recordingAgent{}}, Workspace: &fakeWorkspace{},
		Store: st, Messenger: &fakeMessenger{}, Lifecycle: &fakeLCM{store: st}, DataDir: dataDir,
		LookPath: func(string) (string, error) { return "/bin/true", nil },
	}), st, dataDir
}

// The chat's `ao mcp` server offers a2ui_render only for measured agents while
// the beta is on, and carries the guide's path, so the tool and the pointer to
// its guide come from one decision.
func TestAOMCPServerFollowsA2UIBeta(t *testing.T) {
	m, _, dataDir := newA2UITestManager(t)
	enabled := false
	m.SetA2UIChatEnabled(func(context.Context) bool { return enabled })
	env := map[string]string{EnvSessionID: "mer-1"}
	for _, harness := range []domain.AgentHarness{domain.HarnessClaudeCode, domain.HarnessCodex, domain.HarnessGemini} {
		for _, on := range []bool{false, true} {
			enabled = on
			servers := m.aoMCPServers(context.Background(), harness, env)
			if len(servers) != 1 {
				t.Fatalf("ao tool servers = %v", servers)
			}
			got := servers[0].Env[config.EnvA2UIChat]
			if want := on && harness != domain.HarnessGemini; (got != "") != want {
				t.Fatalf("%s beta=%v: server env = %v", harness, on, servers[0].Env)
			}
			if got != "" && (!strings.HasPrefix(got, strings.ReplaceAll(dataDir, `\`, "/")) || !strings.HasSuffix(got, "/skills/using-ao/commands/a2ui.md")) {
				t.Fatalf("guide path = %q", got)
			}
		}
	}
}

// The guide is read on demand through the tool's description; the standing
// prompt carries neither the guide nor a pointer to it.
func TestBuildSystemPromptCarriesNoA2UISection(t *testing.T) {
	ctx := context.Background()
	m, st, _ := newA2UITestManager(t)
	m.SetA2UIChatEnabled(func(context.Context) bool { return true })
	rec, err := st.CreateSession(ctx, domain.SessionRecord{ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode})
	if err != nil {
		t.Fatal(err)
	}
	sp, err := m.buildSystemPrompt(ctx, domain.KindWorker, "mer", rec.ID, "", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"## A2UI", "a2ui_render", "commands/a2ui.md"} {
		if strings.Contains(sp, leak) {
			t.Fatalf("the standing prompt carries %q; the guide is read on demand through the tool", leak)
		}
	}
}
