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
)

// Variables that count as the project's own agent settings.
var (
	agentSettingPrefixes = []string{"ANTHROPIC_", "CLAUDE_", "AWS_", "GOOGLE_", "GCLOUD_", "CLOUD_ML_", "CLOUDSDK_"}
	agentSettingNames    = []string{"HOME", "USERPROFILE", "XDG_CONFIG_HOME", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"}
)

// Only these agents may take a one-off run, each adding prefixes to the variables above.
var oneOffRunAgents = map[domain.AgentHarness][]string{
	domain.HarnessClaudeCode: nil,
	domain.HarnessCodex:      {"OPENAI_", "CODEX_", "AO_CODEX_ENDPOINT_", "AZURE_OPENAI_"},
}

var errOneOffRunOff = errors.New("one-off runs are off for this agent or project")

// checkOneOffRun refuses the small model call AO makes beside a session's own.
func (m *Manager) checkOneOffRun(ctx context.Context, projectID domain.ProjectID, harness domain.AgentHarness) error {
	if _, may := oneOffRunAgents[harness]; !may {
		return errOneOffRunOff
	}
	project, err := m.loadProject(ctx, projectID)
	if err != nil {
		return err
	}
	own, err := m.hasOwnAgentSettings(ctx, project, harness)
	if err != nil {
		return err
	}
	if own {
		return errOneOffRunOff
	}
	return nil
}

// hasOwnAgentSettings checks the project's and workspace repos' env, and Claude Code's settings files.
func (m *Manager) hasOwnAgentSettings(ctx context.Context, project domain.ProjectRecord, harness domain.AgentHarness) (bool, error) {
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
	prefixes := oneOffRunAgents[harness]
	if slices.ContainsFunc(envs, func(env map[string]string) bool { return hasAgentSetting(env, prefixes...) }) {
		return true, nil
	}
	if harness != domain.HarnessClaudeCode {
		return false, nil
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

func hasAgentSetting[V any](env map[string]V, morePrefixes ...string) bool {
	prefixes := slices.Concat(agentSettingPrefixes, morePrefixes)
	for key := range env {
		name := strings.ToUpper(key)
		if slices.Contains(agentSettingNames, name) || slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(name, prefix) }) {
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
