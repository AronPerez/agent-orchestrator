package sessionmanager

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// defaultAccountEnv is the account a new session would start on, read without binding one.
type defaultAccountEnv interface {
	DefaultLaunchEnv(context.Context, domain.AgentHarness) (map[string]string, error)
}

// Variables that count as the project's own agent settings.
var (
	agentSettingPrefixes = []string{"ANTHROPIC_", "CLAUDE_", "AWS_", "GOOGLE_", "GCLOUD_", "CLOUD_ML_", "CLOUDSDK_"}
	agentSettingNames    = []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"}
)

// ProjectOrchestratorAgent is the running orchestrator's agent and model, or a new one's.
func (m *Manager) ProjectOrchestratorAgent(ctx context.Context, projectID domain.ProjectID) (ports.ProjectAgent, error) {
	project, err := m.loadProject(ctx, projectID)
	if err != nil {
		return ports.ProjectAgent{}, err
	}
	own, err := m.hasOwnAgentSettings(ctx, project)
	if err != nil {
		return ports.ProjectAgent{}, err
	}
	sessions, err := m.store.ListSessions(ctx, projectID)
	if err != nil {
		return ports.ProjectAgent{}, errors.Errorf("list sessions for %s: %w", projectID, err)
	}
	var running domain.SessionRecord
	for _, rec := range sessions {
		if rec.Kind == domain.KindOrchestrator && !rec.IsTerminated && (running.ID == "" || rec.CreatedAt.After(running.CreatedAt)) {
			running = rec
		}
	}
	if running.ID != "" {
		return ports.ProjectAgent{ProjectID: projectID, SessionID: running.ID, Harness: running.Harness, Model: running.Metadata.Model, OwnSettings: own}, nil
	}
	harness := effectiveHarness("", domain.KindOrchestrator, project.Config)
	spawn := m.withSavedModelDefault(ctx, ports.SpawnConfig{ProjectID: projectID, Kind: domain.KindOrchestrator, Harness: harness}, project.Config)
	config := applySpawnAgentConfig(effectiveAgentConfig(harness, domain.KindOrchestrator, project.Config), spawn.AgentConfig)
	return ports.ProjectAgent{ProjectID: projectID, Harness: harness, Model: config.Model, OwnSettings: own}, nil
}

// hasOwnAgentSettings checks the project's and workspace repos' env and settings files.
func (m *Manager) hasOwnAgentSettings(ctx context.Context, project domain.ProjectRecord) (bool, error) {
	envs := []map[string]string{project.Config.Env}
	dirs := []string{project.Path}
	if project.Kind.WithDefault() == domain.ProjectKindWorkspace {
		repos, err := m.store.ListWorkspaceRepos(ctx, project.ID)
		if err != nil {
			return false, errors.Errorf("list repos for %s: %w", project.ID, err)
		}
		for _, repo := range repos {
			envs = append(envs, repo.Setup.Env)
			dirs = append(dirs, repo.SourcePathUnder(project.Path))
		}
	}
	if slices.ContainsFunc(envs, hasAgentSetting[string]) {
		return true, nil
	}
	for _, dir := range dirs {
		for _, name := range []string{"settings.json", "settings.local.json"} {
			if settingsFileCountsAsOwn(filepath.Join(dir, ".claude", name)) {
				return true, nil
			}
		}
	}
	return false, nil
}

func hasAgentSetting[V any](env map[string]V) bool {
	for key := range env {
		name := strings.ToUpper(key)
		if slices.Contains(agentSettingNames, name) || slices.ContainsFunc(agentSettingPrefixes, func(prefix string) bool { return strings.HasPrefix(name, prefix) }) {
			return true
		}
	}
	return false
}

// settingsFileCountsAsOwn is also true for a file that exists but cannot be checked.
func settingsFileCountsAsOwn(path string) bool {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	defer func() { _ = file.Close() }()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return true
	}
	raw, err := io.ReadAll(io.LimitReader(file, claudeManagedPolicyMaxBytes+1))
	if err != nil || len(raw) > claudeManagedPolicyMaxBytes {
		return true
	}
	var settings struct {
		Env          map[string]json.RawMessage `json:"env"`
		APIKeyHelper json.RawMessage            `json:"apiKeyHelper"`
	}
	return json.Unmarshal(raw, &settings) != nil || len(settings.APIKeyHelper) > 0 || hasAgentSetting(settings.Env)
}

// ProjectInstructions is the project's rules for both roles, less any unreadable rules file.
func (m *Manager) ProjectInstructions(ctx context.Context, projectID domain.ProjectID) (string, error) {
	project, err := m.loadProject(ctx, projectID)
	if err != nil {
		return "", err
	}
	var parts []string
	for _, role := range []struct {
		title string
		rules projectRulesConfig
	}{
		{"For the orchestrator:", projectRulesConfig{ProjectPath: project.Path, Rules: project.Config.OrchestratorRules, RulesFile: project.Config.OrchestratorRulesFile, RulesFileField: "orchestratorRulesFile"}},
		{"For workers:", projectRulesConfig{ProjectPath: project.Path, Rules: project.Config.AgentRules, RulesFile: project.Config.AgentRulesFile, RulesFileField: "agentRulesFile"}},
	} {
		rules, err := buildProjectRules(role.rules)
		if err != nil {
			m.logger.Warn("project instructions: rules file left out", "projectID", projectID, "error", err)
			rules = strings.TrimSpace(role.rules.Rules)
		}
		if rules != "" {
			parts = append(parts, role.title+"\n"+rules)
		}
	}
	return strings.Join(parts, "\n\n"), nil
}

// RunProjectBackgroundTask runs one locked model call, with no session or usage record of its own.
func (m *Manager) RunProjectBackgroundTask(ctx context.Context, agent ports.ProjectAgent, systemPrompt, prompt string) (string, error) {
	runner, ok := m.chat.(chatBackgroundTaskRunner)
	if !ok {
		return "", ports.ErrChatUnsupported
	}
	return m.runUnpublishedTask(ctx, domain.SessionRecord{
		ID: agent.SessionID, ProjectID: agent.ProjectID, Kind: domain.KindOrchestrator,
		Harness: agent.Harness, Metadata: domain.SessionMetadata{Model: agent.Model},
	}, systemPrompt, prompt, nil, runner.RunBackgroundTask, nil, true)
}

// addDefaultAccountEnv applies a new session's account; a custom endpoint still wins.
func (m *Manager) addDefaultAccountEnv(ctx context.Context, harness domain.AgentHarness, env map[string]string) error {
	accounts, ok := m.agentAccounts.(defaultAccountEnv)
	if !ok {
		return nil
	}
	accountEnv, err := accounts.DefaultLaunchEnv(ctx, harness)
	if err != nil {
		return err
	}
	endpointEnv, err := m.loadHarnessEndpointEnv(harness, nil, envKeysCaseInsensitive)
	if err != nil {
		return err
	}
	for _, values := range []map[string]string{accountEnv, endpointEnv} {
		for key, value := range values {
			setProtectedEnv(env, key, value, envKeysCaseInsensitive)
		}
	}
	return nil
}

func (m *Manager) hasCustomEndpoint(harness domain.AgentHarness) bool {
	endpointEnv, err := m.loadHarnessEndpointEnv(harness, nil, envKeysCaseInsensitive)
	return err == nil && len(endpointEnv) > 0
}
