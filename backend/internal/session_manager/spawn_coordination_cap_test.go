package sessionmanager

import (
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// newManagerWithProjectApproval sets project "mer"'s approval setting and its
// worker role's, and registers a local orchestrator "starter" in "mer" on
// starterMode when that is set.
func newManagerWithProjectApproval(projectSetting, roleSetting, starterMode domain.PermissionMode) (*Manager, *fakeRuntime) {
	m, st, rt, _ := newManager()
	project := st.projects["mer"]
	project.Config.AgentConfig.Permissions = projectSetting
	project.Config.Worker.AgentConfig.Permissions = roleSetting
	st.projects["mer"] = project
	if starterMode != "" {
		st.sessions["starter"] = domain.SessionRecord{
			ID: "starter", ProjectID: "mer", Kind: domain.KindOrchestrator, Harness: domain.HarnessClaudeCode,
			Metadata: domain.SessionMetadata{Permissions: starterMode},
		}
	}
	return m, rt
}

func TestSpawnWithProjectCapKeepsApprovalModeWithinProjectSetting(t *testing.T) {
	const (
		bypass      = domain.PermissionModeBypassPermissions
		auto        = domain.PermissionModeAuto
		defaultMode = domain.PermissionModeDefault
	)
	for _, tc := range []struct {
		name           string
		uncapped       bool
		harness        domain.AgentHarness
		projectSetting domain.PermissionMode
		roleSetting    domain.PermissionMode
		starterMode    domain.PermissionMode // names local orchestrator "starter" on this mode as the parent
		parentHostID   string
		requested      domain.PermissionMode
		want           domain.PermissionMode // empty: the spawn is refused
	}{
		{name: "no setting and no parent fields, bypass asked", requested: bypass},
		{name: "no setting and no parent fields, nothing asked", want: auto},
		{name: "project bypass, bypass asked", projectSetting: bypass, requested: bypass, want: bypass},
		{name: "project bypass, nothing asked", projectSetting: bypass, want: bypass},
		{name: "worker role auto under project bypass, bypass asked", projectSetting: bypass, roleSetting: auto, requested: bypass},
		{name: "worker role auto under project bypass, nothing asked", projectSetting: bypass, roleSetting: auto, want: auto},
		{name: "uncapped, no setting, bypass asked", uncapped: true, requested: bypass, want: bypass},
		{name: "parent on another host, bypass asked", parentHostID: "h_unknown", requested: bypass},
		{name: "parent on another host, nothing asked", parentHostID: "h_unknown", want: auto},
		{name: "local orchestrator on bypass as parent, nothing asked", starterMode: bypass, want: auto},
		{name: "local orchestrator on bypass as parent, bypass asked", starterMode: bypass, requested: bypass},
		{name: "local orchestrator on default as parent, nothing asked", starterMode: defaultMode, want: defaultMode},
		{name: "codex, no setting, default asked", harness: domain.HarnessCodex, requested: defaultMode},
		{name: "codex, uncapped, default asked", harness: domain.HarnessCodex, uncapped: true, requested: defaultMode, want: defaultMode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, rt := newManagerWithProjectApproval(tc.projectSetting, tc.roleSetting, tc.starterMode)
			cfg := ports.SpawnConfig{
				ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode,
				CapApprovalAtProject: !tc.uncapped,
				AgentConfig:          ports.AgentConfig{Permissions: tc.requested},
			}
			if tc.harness != "" {
				cfg.Harness = tc.harness
			}
			if tc.starterMode != "" {
				cfg.ParentSessionID = "starter"
			}
			if tc.parentHostID != "" {
				cfg.ParentHostID, cfg.ParentSessionID = tc.parentHostID, "elsewhere-1"
			}
			_, _, _, err := m.Spawn(ctx, cfg)
			if tc.want == "" {
				if !errors.Is(err, ErrSpawnPermissionExceedsPolicy) {
					t.Fatalf("spawn error = %v, want %v (worker mode %q)", err, ErrSpawnPermissionExceedsPolicy, rt.lastCfg.Env[EnvPermissionMode])
				}
				if rt.created != 0 {
					t.Fatalf("sessions started = %d, want 0", rt.created)
				}
				return
			}
			if err != nil {
				t.Fatalf("spawn: %v", err)
			}
			if rt.created != 1 {
				t.Fatalf("sessions started = %d, want 1", rt.created)
			}
			if got := rt.lastCfg.Env[EnvPermissionMode]; got != string(tc.want) {
				t.Fatalf("worker mode = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSubagentWithProjectCapKeepsApprovalModeWithinProjectSetting(t *testing.T) {
	for _, tc := range []struct {
		name      string
		requested domain.PermissionMode
		want      domain.PermissionMode // empty: the spawn is refused
	}{
		{"parent on bypass, nothing asked", "", domain.PermissionModeAuto},
		{"parent on bypass, bypass asked", domain.PermissionModeBypassPermissions, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launcher := &recordingLauncher{}
			m, st, _ := newChatManager(t, launcher)
			deferred := deferredBackground(m)
			parent := subagentParent(t, st, domain.PermissionModeBypassPermissions)
			cfg := subagentConfig(parent.ID)
			cfg.CapApprovalAtProject = true
			cfg.AgentConfig.Permissions = tc.requested

			_, _, _, err := m.Spawn(ctx, cfg)
			for _, work := range *deferred {
				work()
			}

			if tc.want == "" {
				if !errors.Is(err, ErrSpawnPermissionExceedsPolicy) {
					t.Fatalf("spawn error = %v, want %v", err, ErrSpawnPermissionExceedsPolicy)
				}
				if len(launcher.started) != 0 {
					t.Fatalf("chat starts = %d, want 0", len(launcher.started))
				}
				return
			}
			if err != nil {
				t.Fatalf("spawn: %v", err)
			}
			if len(launcher.started) != 1 || launcher.started[0].Permissions != tc.want {
				t.Fatalf("started = %+v, want one subagent on %q", launcher.started, tc.want)
			}
		})
	}
}

func TestBotWorkerWithProjectCapRefusesModeAboveBotSetting(t *testing.T) {
	for _, tc := range []struct {
		name   string
		capped bool
	}{
		{"capped, no bot setting, bypass asked", true},
		{"uncapped, no bot setting, bypass asked", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBotFixture(t)
			home := f.spawnHome(t)
			homeStarts := len(f.chat.started)

			_, _, _, err := f.m.Spawn(ctx, ports.SpawnConfig{
				Kind: domain.KindWorker, ParentSessionID: home.ID, Prompt: "Fix the login crash",
				AgentConfig:          ports.AgentConfig{Permissions: domain.PermissionModeBypassPermissions},
				CapApprovalAtProject: tc.capped,
			})

			if tc.capped {
				if !errors.Is(err, ErrSpawnPermissionExceedsPolicy) {
					t.Fatalf("spawn error = %v, want %v", err, ErrSpawnPermissionExceedsPolicy)
				}
				if len(f.chat.started) != homeStarts {
					t.Fatalf("chat starts = %d, want only the home's %d", len(f.chat.started), homeStarts)
				}
				return
			}
			if err != nil {
				t.Fatalf("spawn: %v", err)
			}
			if len(f.chat.started) != homeStarts+1 {
				t.Fatalf("chat starts = %d, want %d", len(f.chat.started), homeStarts+1)
			}
			if got := f.chat.started[len(f.chat.started)-1].Permissions; got != domain.PermissionModeBypassPermissions {
				t.Fatalf("worker mode = %q, want %q", got, domain.PermissionModeBypassPermissions)
			}
		})
	}
}

func TestSpawnWithProjectCapWritesCodexModeWithinAuto(t *testing.T) {
	m, rt := newManagerWithProjectApproval("", "", "")
	_, _, _, err := m.Spawn(ctx, ports.SpawnConfig{
		ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessCodex, CapApprovalAtProject: true,
	})
	if err != nil {
		t.Fatalf("spawn: %v", err)
	}
	got := domain.PermissionMode(rt.lastCfg.Env[EnvPermissionMode])
	if got == "" || got == domain.PermissionModeDefault ||
		permissionRank(domain.PortablePermissionMode(domain.HarnessCodex, got)) > permissionRank(domain.PermissionModeAuto) {
		t.Fatalf("codex worker mode = %q, want a mode within %q that is neither empty nor %q", got, domain.PermissionModeAuto, domain.PermissionModeDefault)
	}
}
