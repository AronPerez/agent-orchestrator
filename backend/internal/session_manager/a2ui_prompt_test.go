package sessionmanager

import (
	"context"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func newA2UITestManager(t *testing.T) (*Manager, *fakeStore) {
	t.Helper()
	st := newFakeStore()
	return New(Deps{
		Runtime: &fakeRuntime{}, Agents: singleAgent{agent: &recordingAgent{}}, Workspace: &fakeWorkspace{},
		Store: st, Messenger: &fakeMessenger{}, Lifecycle: &fakeLCM{store: st}, DataDir: t.TempDir(),
		LookPath: func(string) (string, error) { return "/bin/true", nil },
	}), st
}

// Only Claude Code and Codex chats started while the beta is on get the
// pointer to the guide; the guide itself is not in the prompt.
func TestBuildSystemPromptA2UIPointerFollowsBetaAndHarness(t *testing.T) {
	ctx := context.Background()
	m, st := newA2UITestManager(t)
	enabled := false
	m.SetA2UIChatEnabled(func(context.Context) bool { return enabled })

	for _, harness := range []domain.AgentHarness{domain.HarnessClaudeCode, domain.HarnessCodex, domain.HarnessGemini} {
		rec, err := st.CreateSession(ctx, domain.SessionRecord{ProjectID: "mer", Kind: domain.KindWorker, Harness: harness})
		if err != nil {
			t.Fatal(err)
		}
		for _, on := range []bool{false, true} {
			enabled = on
			for _, chat := range []bool{false, true} {
				sp, err := m.buildSystemPrompt(ctx, domain.KindWorker, "mer", rec.ID, "", chat)
				if err != nil {
					t.Fatalf("buildSystemPrompt: %v", err)
				}
				want := on && chat && harness != domain.HarnessGemini
				if got := strings.Contains(sp, "## A2UI chat surfaces (beta)"); got != want {
					t.Fatalf("%s beta=%v chat=%v: pointer present=%v, want %v", harness, on, chat, got, want)
				}
				if want {
					for _, s := range []string{"`a2ui_render`", "commands/a2ui.md", "no buttons or inputs", "`html_render`"} {
						if !strings.Contains(sp, s) {
							t.Fatalf("pointer missing %q", s)
						}
					}
					if strings.Contains(sp, "EntityLink") {
						t.Fatal("the catalog guide leaked into the standing prompt; it is read on demand")
					}
				}
			}
		}
	}
}

// The chat's `ao mcp` server offers a2ui_render only for measured agents while
// the beta is on.
func TestAOMCPServerFollowsA2UIBeta(t *testing.T) {
	m, _ := newA2UITestManager(t)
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
			want := on && harness != domain.HarnessGemini
			if got := servers[0].Env[config.EnvA2UIChat] == "1"; got != want {
				t.Fatalf("%s beta=%v: server env = %v", harness, on, servers[0].Env)
			}
		}
	}
}
