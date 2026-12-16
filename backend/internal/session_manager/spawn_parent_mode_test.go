package sessionmanager

import (
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// newManagerWithStarter registers the target project "mer", whose workers run
// with bypass-permissions, a second project "other" with the same settings, and
// the starting session "starter" in starterProject.
func newManagerWithStarter(starterProject domain.ProjectID, starterKind domain.SessionKind, starterMode domain.PermissionMode) (*Manager, *fakeRuntime) {
	m, st, rt, _ := newManager()
	target := st.projects["mer"]
	target.Config.Worker.AgentConfig.Permissions = domain.PermissionModeBypassPermissions
	st.projects["mer"] = target
	other := target
	other.ID = "other"
	st.projects["other"] = other
	st.sessions["starter"] = domain.SessionRecord{
		ID: "starter", ProjectID: starterProject, Kind: starterKind, Harness: domain.HarnessClaudeCode,
		Metadata: domain.SessionMetadata{Permissions: starterMode},
	}
	return m, rt
}

func TestSpawnWorkerModeWithoutRequestFollowsStarter(t *testing.T) {
	for _, tc := range []struct {
		name    string
		project domain.ProjectID
		kind    domain.SessionKind
		want    domain.PermissionMode
	}{
		{"worker in other project", "other", domain.KindWorker, domain.PermissionModeAuto},
		{"orchestrator in other project", "other", domain.KindOrchestrator, domain.PermissionModeAuto},
		{"worker in same project", "mer", domain.KindWorker, domain.PermissionModeAuto},
		{"orchestrator in same project uses project mode", "mer", domain.KindOrchestrator, domain.PermissionModeBypassPermissions},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, rt := newManagerWithStarter(tc.project, tc.kind, domain.PermissionModeAuto)
			_, _, _, err := m.Spawn(ctx, ports.SpawnConfig{
				ProjectID: "mer", Kind: domain.KindWorker, ParentSessionID: "starter", Harness: domain.HarnessClaudeCode,
			})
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

func TestSpawnRefusesRequestedModeLooserThanStarter(t *testing.T) {
	for _, tc := range []struct {
		name    string
		project domain.ProjectID
		kind    domain.SessionKind
	}{
		{"worker in other project", "other", domain.KindWorker},
		{"orchestrator in other project", "other", domain.KindOrchestrator},
		{"worker in same project", "mer", domain.KindWorker},
	} {
		for _, starterMode := range []domain.PermissionMode{domain.PermissionModeDefault, domain.PermissionModeAcceptEdits} {
			t.Run(tc.name+" on "+string(starterMode), func(t *testing.T) {
				m, rt := newManagerWithStarter(tc.project, tc.kind, starterMode)
				_, _, _, err := m.Spawn(ctx, ports.SpawnConfig{
					ProjectID: "mer", Kind: domain.KindWorker, ParentSessionID: "starter", Harness: domain.HarnessClaudeCode,
					AgentConfig: ports.AgentConfig{Permissions: domain.PermissionModeBypassPermissions},
				})
				if !errors.Is(err, ErrSpawnPermissionExceedsPolicy) {
					t.Fatalf("spawn error = %v, want %v (worker mode %q)", err, ErrSpawnPermissionExceedsPolicy, rt.lastCfg.Env[EnvPermissionMode])
				}
				if rt.created != 0 {
					t.Fatalf("sessions started = %d, want 0", rt.created)
				}
			})
		}
	}
}
