package sessionmanager

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	agentregistry "github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/registry"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

var oneOffRunCases = []struct {
	name, settings string
	env            map[string]string
	runs           bool
}{
	{name: "an ordinary variable", env: map[string]string{"DATABASE_URL": "postgres://example"}, runs: true},
	{name: "an agent variable", env: map[string]string{"ANTHROPIC_BASE_URL": "https://gateway.example.com"}},
	{name: "a settings file that cannot be read", settings: "{"},
}

var oneOffRunPicture = []ports.SpawnAttachment{{Ext: ".png", Data: []byte("\x89PNG\r\n\x1a\npicture")}}

func useOneOffRunProject(t *testing.T, st *fakeStore, env map[string]string, settings string) {
	t.Helper()
	project := st.projects[string(chatTestProject)]
	project.Config.Env, project.Path = env, t.TempDir()
	st.projects[string(chatTestProject)] = project
	if settings != "" {
		writeClaudeSettings(t, project.Path, "settings.json", settings)
	}
}

func TestSessionOneOffRunInAProjectWithItsOwnAgentSettings(t *testing.T) {
	for _, tt := range oneOffRunCases {
		t.Run(tt.name, func(t *testing.T) {
			launcher := &recordingLauncher{}
			m, st, _ := newChatManager(t, launcher)
			useOneOffRunProject(t, st, tt.env, tt.settings)
			st.sessions["mer-1"] = domain.SessionRecord{ID: "mer-1", ProjectID: chatTestProject, Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode}

			_, err := m.RunBackgroundTaskWithAttachments(context.Background(), "mer-1", "title only", "do the thing", oneOffRunPicture)
			if (err == nil) != tt.runs || (len(launcher.background) == 1) != tt.runs {
				t.Fatalf("error = %v after %d runs, want a run: %v", err, len(launcher.background), tt.runs)
			}
			if _, err := os.Stat(filepath.Join(m.dataDir, "background-tasks")); os.IsNotExist(err) == tt.runs {
				t.Fatalf("temporary folder root: %v, want one: %v", err, tt.runs)
			}
		})
	}
}

func TestTaskNamingInAProjectWithItsOwnAgentSettings(t *testing.T) {
	for _, tt := range oneOffRunCases {
		t.Run(tt.name, func(t *testing.T) {
			launcher := &taskNamingLauncher{result: `{"title":"Fix login redirect","slug":"login-redirect"}`}
			m, st, _ := newChatManager(t, launcher)
			useOneOffRunProject(t, st, tt.env, tt.settings)
			m.runBackground = func(work func()) { work() }
			cfg := asyncChatSpawnConfig("Fix login redirect")
			cfg.Harness, cfg.NameFromPrompt, cfg.AgentConfigResolved = domain.HarnessClaudeCode, true, true
			cfg.Attachments = oneOffRunPicture

			wait, stop := m.startTaskNaming(cfg, domain.SessionRecord{ID: "mer-1", ProjectID: chatTestProject, Harness: domain.HarnessClaudeCode}, st.projects[string(chatTestProject)].Config)
			defer stop()
			want := "fix-login-redirect"
			if tt.runs {
				want = "login-redirect"
			}
			if got := wait(); got.Slug != want || (len(launcher.background) == 1) != tt.runs {
				t.Fatalf("name = %+v after %d runs, want %q", got, len(launcher.background), want)
			}
		})
	}
}

func TestSessionOneOffRunForEveryAgent(t *testing.T) {
	harnesses := []domain.AgentHarness{"made-up-agent"}
	for _, agent := range agentregistry.Harnessed() {
		harnesses = append(harnesses, agent.Harness)
	}
	for _, harness := range harnesses {
		t.Run(string(harness), func(t *testing.T) {
			launcher := &recordingLauncher{}
			m, st, _ := newChatManager(t, launcher)
			st.sessions["mer-1"] = domain.SessionRecord{ID: "mer-1", ProjectID: chatTestProject, Kind: domain.KindWorker, Harness: harness}

			_, err := m.RunBackgroundTask(context.Background(), "mer-1", "suggest only", "the transcript")
			runs := harness == domain.HarnessClaudeCode || harness == domain.HarnessCodex
			if (err == nil) != runs || (len(launcher.background) == 1) != runs {
				t.Fatalf("error = %v after %d runs, want a run: %v", err, len(launcher.background), runs)
			}
		})
	}
}

func TestSessionOneOffRunReadsTheVariablesOfItsAgent(t *testing.T) {
	claude, codex := domain.HarnessClaudeCode, domain.HarnessCodex
	for _, tt := range []struct {
		harness  domain.AgentHarness
		variable string
		runs     bool
	}{
		{claude, "ANTHROPIC_BASE_URL", false},
		{claude, "OPENAI_API_KEY", true},
		{claude, "INVENTED_WIDGET_API_KEY", true},
		{codex, "ANTHROPIC_BASE_URL", false},
		{codex, "https_proxy", false},
		{codex, "OPENAI_BASE_URL", false},
		{codex, "CODEX_HOME", false},
		{codex, "AO_CODEX_ENDPOINT_API_KEY", false},
		{codex, "AZURE_OPENAI_ENDPOINT", false},
		{codex, "AZURE_STORAGE_ACCOUNT", true},
		{codex, "INVENTED_WIDGET_API_KEY", true},
	} {
		t.Run(string(tt.harness)+" "+tt.variable, func(t *testing.T) {
			launcher := &recordingLauncher{}
			m, st, _ := newChatManager(t, launcher)
			useOneOffRunProject(t, st, map[string]string{tt.variable: "value"}, "")
			st.sessions["mer-1"] = domain.SessionRecord{ID: "mer-1", ProjectID: chatTestProject, Kind: domain.KindWorker, Harness: tt.harness}

			_, err := m.RunBackgroundTask(context.Background(), "mer-1", "title only", "do the thing")
			if (err == nil) != tt.runs || (len(launcher.background) == 1) != tt.runs {
				t.Fatalf("error = %v after %d runs, want a run: %v", err, len(launcher.background), tt.runs)
			}
		})
	}
}

func TestSessionOneOffRunForCodexDoesNotReadClaudeSettings(t *testing.T) {
	launcher := &recordingLauncher{}
	m, st, _ := newChatManager(t, launcher)
	useOneOffRunProject(t, st, nil, `{"apiKeyHelper":"./key.sh"}`)
	st.sessions["mer-1"] = domain.SessionRecord{ID: "mer-1", ProjectID: chatTestProject, Kind: domain.KindWorker, Harness: domain.HarnessCodex}

	if _, err := m.RunBackgroundTask(context.Background(), "mer-1", "title only", "do the thing"); err != nil || len(launcher.background) != 1 {
		t.Fatalf("error = %v after %d runs, want a run", err, len(launcher.background))
	}
}
