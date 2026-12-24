package sessionmanager

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/box"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/mcpserver"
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
	m.SetAOMCP(func(sessionID, cuaTarget string, a2ui bool) (ports.ChatMCPServerConfig, bool) {
		headers := map[string]string{"Authorization": "Bearer hmac-" + sessionID}
		if cuaTarget != "" {
			headers[mcpserver.HeaderComputerUseTarget] = cuaTarget
		}
		if a2ui {
			headers[mcpserver.HeaderA2UI] = "1"
		}
		return ports.ChatMCPServerConfig{
			Name:    "ao",
			Type:    "http",
			URL:     "http://127.0.0.1:4321/mcp/s/" + sessionID + "/ao",
			Headers: headers,
		}, true
	})
	env := map[string]string{EnvSessionID: "mer-1", EnvRunFile: "/ao-test/running.json", EnvDataDir: dataDir}
	wantGuide := a2uiGuide(dataDir)

	for _, harness := range []domain.AgentHarness{domain.HarnessClaudeCode, domain.HarnessCodex} {
		servers := m.AOMCPServersForHarness(context.Background(), harness, "/work/repo", env)
		if len(servers) != 1 || servers[0].Type != "http" || servers[0].Headers["Authorization"] != "Bearer hmac-mer-1" ||
			servers[0].Headers[mcpserver.HeaderA2UI] != "1" {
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

func TestAOMCPServersForLiveSwitchPreservesLaunchSettings(t *testing.T) {
	ctx := context.Background()
	m, _, dataDir := newA2UITestManager(t)
	cuaOn, canvasOn := true, true
	m.SetComputerUseEnabled(func(context.Context) bool { return cuaOn })
	m.SetComputerUseRemote(func(context.Context) (string, string) { return "host-mac", "Studio" })
	m.SetCanvasEnabled(func(context.Context) bool { return canvasOn })
	m.SetAOMCP(func(sessionID, cuaTarget string, a2ui bool) (ports.ChatMCPServerConfig, bool) {
		headers := map[string]string{"Authorization": "Bearer hmac-" + sessionID}
		if cuaTarget != "" {
			headers[mcpserver.HeaderComputerUseTarget] = cuaTarget
		}
		if a2ui {
			headers[mcpserver.HeaderA2UI] = "1"
		}
		return ports.ChatMCPServerConfig{
			Name:    "ao",
			Type:    "http",
			URL:     "http://127.0.0.1:4321/mcp/s/" + sessionID + "/ao",
			Headers: headers,
		}, true
	})

	env := map[string]string{EnvSessionID: "mer-1", EnvRunFile: "/ao-test/running.json", EnvDataDir: dataDir}
	wantGuide := a2uiGuide(dataDir)

	initialOn := m.AOMCPServersForHarness(ctx, domain.HarnessGemini, "/work/repo", env)
	if len(initialOn) != 1 || initialOn[0].Env[envComputerUse] != "1" ||
		initialOn[0].Env[envComputerUseTarget] != "host-mac" || initialOn[0].Env[envCanvas] != "1" {
		t.Fatalf("initial Gemini with CUA+Canvas ON = %+v", initialOn)
	}

	cuaOn, canvasOn = false, false
	toClaude := m.AOMCPServersForLiveSwitch(ctx, domain.HarnessClaudeCode, "/work/repo", env, &initialOn[0])
	if len(toClaude) != 1 || toClaude[0].Type != "http" ||
		toClaude[0].Headers[mcpserver.HeaderComputerUseTarget] != "host-mac" ||
		toClaude[0].Headers[mcpserver.HeaderA2UI] != "1" ||
		toClaude[0].Relay == nil ||
		toClaude[0].Relay.Env[config.EnvA2UIChat] != wantGuide ||
		toClaude[0].Relay.Env[envComputerUse] != "1" ||
		toClaude[0].Relay.Env[envComputerUseTarget] != "host-mac" ||
		toClaude[0].Relay.Env[envCanvas] != "1" {
		t.Fatalf("switch Gemini->Claude after turning CUA+Canvas OFF = %+v", toClaude)
	}

	backGemini := m.AOMCPServersForLiveSwitch(ctx, domain.HarnessGemini, "/work/repo", env, &toClaude[0])
	if len(backGemini) != 1 || backGemini[0].Type != "stdio" || backGemini[0].Relay != nil ||
		backGemini[0].Env[config.EnvA2UIChat] != "" ||
		backGemini[0].Env[envComputerUse] != "1" ||
		backGemini[0].Env[envComputerUseTarget] != "host-mac" ||
		backGemini[0].Env[envCanvas] != "1" {
		t.Fatalf("switch Claude->Gemini while CUA+Canvas OFF = %+v", backGemini)
	}

	initialOff := m.AOMCPServersForHarness(ctx, domain.HarnessClaudeCode, "/work/repo", env)
	if len(initialOff) != 1 || initialOff[0].Headers[mcpserver.HeaderComputerUseTarget] != "" ||
		initialOff[0].Relay == nil || initialOff[0].Relay.Env[envCanvas] != "" || initialOff[0].Relay.Env[envComputerUse] != "" {
		t.Fatalf("initial Claude with CUA+Canvas OFF = %+v", initialOff)
	}

	cuaOn, canvasOn = true, true
	offToGemini := m.AOMCPServersForLiveSwitch(ctx, domain.HarnessGemini, "/work/repo", env, &initialOff[0])
	if len(offToGemini) != 1 || offToGemini[0].Type != "stdio" ||
		offToGemini[0].Env[config.EnvA2UIChat] != "" ||
		offToGemini[0].Env[envComputerUse] != "" ||
		offToGemini[0].Env[envComputerUseTarget] != "" ||
		offToGemini[0].Env[envCanvas] != "" {
		t.Fatalf("switch Claude->Gemini after turning CUA+Canvas ON = %+v", offToGemini)
	}
	offToCodex := m.AOMCPServersForLiveSwitch(ctx, domain.HarnessCodex, "/work/repo", env, &offToGemini[0])
	if len(offToCodex) != 1 || offToCodex[0].Type != "http" ||
		offToCodex[0].Headers[mcpserver.HeaderComputerUseTarget] != "" ||
		offToCodex[0].Headers[mcpserver.HeaderA2UI] != "1" ||
		offToCodex[0].Relay == nil ||
		offToCodex[0].Relay.Env[config.EnvA2UIChat] != wantGuide ||
		offToCodex[0].Relay.Env[envComputerUse] != "" ||
		offToCodex[0].Relay.Env[envComputerUseTarget] != "" ||
		offToCodex[0].Relay.Env[envCanvas] != "" {
		t.Fatalf("switch Gemini->Codex after turning CUA+Canvas ON = %+v", offToCodex)
	}
}
