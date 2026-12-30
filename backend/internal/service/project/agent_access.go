package project

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// refuseWorkerStarts is the refusal of an agent's change to workersMayStartWorkers,
// which only the user changes, with either orchestrator mode.
func refuseWorkerStarts() error {
	return apierr.Forbidden("WORKER_STARTS_USER_ONLY",
		"Only the user changes whether workers may start workers. Leave workersMayStartWorkers as it is, or ask the user to change it.")
}

// refuseAgentAccessChange keeps an Orchestrator V2 agent from widening its own
// access through the config: permission modes, env and hook commands are the
// user's. What tells the orchestrator what to do is for the user and that
// orchestrator (refuseOtherAgent). The rest of the config stays open to agents.
// With either orchestrator mode, workersMayStartWorkers is the user's to change.
// Callers hold addMu.
func (m *Service) refuseAgentAccessChange(ctx context.Context, id string, next domain.ProjectConfig) error {
	if caller.From(ctx) == "" {
		return nil
	}
	row, ok, err := m.store.GetProject(ctx, id)
	if err != nil {
		return apierr.Internal("PROJECT_LOAD_FAILED", "Failed to load project")
	}
	if !ok || !row.ArchivedAt.IsZero() {
		return apierr.NotFound("PROJECT_NOT_FOUND", "Unknown project")
	}
	if row.Config.WorkersMayStartWorkers != next.WorkersMayStartWorkers {
		return refuseWorkerStarts()
	}
	if m.mode == nil {
		return nil
	}
	mode, err := m.mode(ctx)
	if err != nil {
		return apierr.Internal("ORCHESTRATOR_MODE_UNREADABLE", "Failed to read the orchestrator mode")
	}
	if mode.WithDefault() != domain.OrchestratorModeV2 {
		return nil
	}
	if sameAccess(row.Config, next) {
		// Unreal Agent runs only bypassed, so choosing it for workers allows bypass.
		if next.Worker.Harness == domain.HarnessUnreal && row.Config.Worker.Harness != domain.HarnessUnreal {
			return apierr.Forbidden("ORCHESTRATOR_ACCESS_USER_ONLY",
				"Unreal Agent runs with permissions bypassed, so an agent cannot make it the worker agent in Orchestrator V2. Ask the user to change it in the app.")
		}
		if sameOrchestratorSettings(row.Config, next) {
			return nil
		}
		return m.refuseOtherAgent(ctx, id)
	}
	return errAccessUserOnly
}

var errAccessUserOnly = apierr.Forbidden("ORCHESTRATOR_ACCESS_USER_ONLY",
	"Permission modes, environment variables and hook commands are not available to agents in Orchestrator V2. Ask the user to change them in the app.")

// limitsCaller reports whether the caller is an Orchestrator V2 agent, which can't change its own access.
func (m *Service) limitsCaller(ctx context.Context) (bool, error) {
	if caller.From(ctx) == "" || m.mode == nil {
		return false, nil
	}
	mode, err := m.mode(ctx)
	if err != nil {
		return false, apierr.Internal("ORCHESTRATOR_MODE_UNREADABLE", "Failed to read the orchestrator mode")
	}
	return mode.WithDefault() == domain.OrchestratorModeV2, nil
}

// refuseAgentReviewerReplacement keeps an Orchestrator V2 agent from dropping a permission mode saved for the reviewer
// of one of the project's workers, which naming one reviewer for all of them does.
func (m *Service) refuseAgentReviewerReplacement(ctx context.Context, id domain.ProjectID, prURLs []string) error {
	if limited, err := m.limitsCaller(ctx); err != nil || !limited {
		return err
	}
	saved, err := m.store.HasWorkerReviewerPermissions(ctx, id, prURLs)
	if err != nil {
		return apierr.Internal("PROJECT_LOAD_FAILED", "Failed to load the project's reviewers")
	}
	if saved {
		return errAccessUserOnly
	}
	return nil
}

// refuseOtherAgent refuses, in Orchestrator V2, a change of a project's
// orchestrator settings by any agent but that project's own orchestrator. A
// call with no session is the user's. Callers have found that the write changes
// one of those settings, and hold addMu.
func (m *Service) refuseOtherAgent(ctx context.Context, id string) error {
	from := domain.SessionID(caller.From(ctx))
	if from == "" || m.mode == nil {
		return nil
	}
	mode, err := m.mode(ctx)
	if err != nil {
		return apierr.Internal("ORCHESTRATOR_MODE_UNREADABLE", "Failed to read the orchestrator mode")
	}
	if mode.WithDefault() != domain.OrchestratorModeV2 {
		return nil
	}
	session, ok, err := m.store.GetSession(ctx, from)
	if err != nil {
		return apierr.Internal("SESSION_LOAD_FAILED", "Failed to load the calling session")
	}
	if ok && session.Kind == domain.KindOrchestrator && session.ProjectID == domain.ProjectID(id) && !session.IsTerminated {
		return nil
	}
	return apierr.Forbidden("ORCHESTRATOR_SETTINGS_RESTRICTED",
		"In Orchestrator V2, only the user and this project's orchestrator change its instructions, orchestrator prompt, identity and objective, reserved decisions, routines and pause. Ask the user, who can change them in Orchestrator settings or ask this project's orchestrator.")
}

// sameOrchestratorSettings reports whether a and b tell the orchestrator the
// same things. Identity is left out: a config write keeps the stored one. An
// empty list and no list are the same.
func sameOrchestratorSettings(a, b domain.ProjectConfig) bool {
	encode := func(c domain.ProjectConfig) ([]byte, error) {
		return json.Marshal(domain.ProjectConfig{
			AgentRules: c.AgentRules, AgentRulesFile: c.AgentRulesFile,
			OrchestratorRules: c.OrchestratorRules, OrchestratorRulesFile: c.OrchestratorRulesFile,
			OrchestratorPrompt: c.OrchestratorPrompt,
			Autonomy:           c.Autonomy, Routines: c.Routines, Paused: c.Paused,
		})
	}
	x, errA := encode(a)
	y, errB := encode(b)
	return errA == nil && errB == nil && bytes.Equal(x, y)
}

func sameAccess(a, b domain.ProjectConfig) bool {
	return maps.Equal(a.Env, b.Env) &&
		slices.Equal(a.PostCreate, b.PostCreate) &&
		slices.Equal(a.PreRemove, b.PreRemove) &&
		slices.Equal(a.Verify, b.Verify) &&
		a.AgentConfig.Permissions == b.AgentConfig.Permissions &&
		a.Worker.AgentConfig.Permissions == b.Worker.AgentConfig.Permissions &&
		a.Orchestrator.AgentConfig.Permissions == b.Orchestrator.AgentConfig.Permissions &&
		maps.Equal(reviewerPermissions(a), reviewerPermissions(b))
}

func reviewerPermissions(c domain.ProjectConfig) map[domain.ReviewerHarness]domain.PermissionMode {
	modes := map[domain.ReviewerHarness]domain.PermissionMode{}
	for _, r := range c.Reviewers {
		if r.AgentConfig.Permissions != "" {
			modes[r.Harness] = r.AgentConfig.Permissions
		}
	}
	return modes
}
