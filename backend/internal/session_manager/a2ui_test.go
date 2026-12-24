package sessionmanager

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/box"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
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

func TestAOMCPServerOffersA2UIForSupportedHarnesses(t *testing.T) {
	m, _, dataDir := newA2UITestManager(t)
	env := map[string]string{EnvSessionID: "mer-1"}
	for _, harness := range []domain.AgentHarness{domain.HarnessClaudeCode, domain.HarnessCodex, domain.HarnessGemini} {
		servers := m.aoMCPServers(context.Background(), harness, env)
		if len(servers) != 1 {
			t.Fatalf("ao tool servers = %v", servers)
		}
		got := servers[0].Env[config.EnvA2UIChat]
		if want := harness != domain.HarnessGemini; (got != "") != want {
			t.Fatalf("%s: server env = %v", harness, servers[0].Env)
		}
		if got != "" && (!strings.HasPrefix(got, strings.ReplaceAll(dataDir, `\`, "/")) || !strings.HasSuffix(got, "/skills/using-ao/commands/a2ui.md")) {
			t.Fatalf("guide path = %q", got)
		}
	}
}

func TestBuildSystemPromptCarriesNoA2UISection(t *testing.T) {
	ctx := context.Background()
	m, st, _ := newA2UITestManager(t)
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

func TestAOMCPServersForHarness(t *testing.T) {
	m, _, dataDir := newA2UITestManager(t)
	m.SetAOMCP(func(sessionID, _ string) (ports.ChatMCPServerConfig, bool) {
		return ports.ChatMCPServerConfig{
			Name:    "ao",
			Type:    "http",
			URL:     "http://127.0.0.1:4321/mcp/s/" + sessionID + "/ao",
			Headers: map[string]string{"Authorization": "Bearer hmac-" + sessionID},
		}, true
	})
	env := map[string]string{EnvSessionID: "mer-1", EnvRunFile: "/ao-test/running.json", EnvDataDir: dataDir}
	wantGuide := a2uiGuide(dataDir)

	for _, harness := range []domain.AgentHarness{domain.HarnessClaudeCode, domain.HarnessCodex} {
		servers := m.AOMCPServersForHarness(context.Background(), harness, "/work/repo", env)
		if len(servers) != 1 || servers[0].Type != "http" || servers[0].Headers["Authorization"] != "Bearer hmac-mer-1" {
			t.Fatalf("%s: servers = %+v", harness, servers)
		}
		if servers[0].Relay == nil || servers[0].Relay.Env[config.EnvA2UIChat] != wantGuide ||
			servers[0].Relay.Env[EnvSessionID] != "mer-1" || servers[0].Relay.Env[EnvRunFile] != "/ao-test/running.json" ||
			servers[0].Relay.Env[EnvDataDir] != dataDir {
			t.Fatalf("%s: relay = %+v", harness, servers[0].Relay)
		}
	}

	gemini := m.AOMCPServersForHarness(context.Background(), domain.HarnessGemini, "/work/repo", env)
	if len(gemini) != 1 || gemini[0].Type != "stdio" || gemini[0].Relay != nil || gemini[0].Env[config.EnvA2UIChat] != "" ||
		gemini[0].Env[EnvSessionID] != "mer-1" || gemini[0].Env[EnvRunFile] != "/ao-test/running.json" || gemini[0].Env[EnvDataDir] != dataDir {
		t.Fatalf("gemini: servers = %+v", gemini)
	}

	if unreal := m.AOMCPServersForHarness(context.Background(), domain.HarnessUnreal, "/work/repo", env); unreal != nil {
		t.Fatalf("unreal: servers = %+v, want nil", unreal)
	}

	walled := filepath.Join("/work", box.Dir, "p1", "mer-1")
	if got := m.AOMCPServersForHarness(context.Background(), domain.HarnessClaudeCode, walled, env); got != nil {
		t.Fatalf("walled workspace: servers = %+v, want nil", got)
	}
}
