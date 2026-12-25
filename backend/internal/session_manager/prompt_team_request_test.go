package sessionmanager

import (
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// An orchestrator asks before it starts a team for another sender. Only where
// autonomy leaves session lifecycle to it is one kind of sender exempt.
func TestOrchestratorInstructionsSayWhenATeamRequestNeedsACall(t *testing.T) {
	const (
		ask    = "Before you start workers for a request that another session or tool sent you"
		exempt = "In this project one kind of request needs no call"
	)
	lifecycle := []domain.DecisionKindID{"session_lifecycle"}
	for name, tc := range map[string]struct {
		autonomy domain.AutonomyConfig
		exempt   bool
	}{
		"off":     {domain.AutonomyConfig{}, false},
		"observe": {domain.AutonomyConfig{Mode: domain.AutonomyObserve}, false},
		"on":      {domain.AutonomyConfig{Mode: domain.AutonomyOn}, true},
		"on, session lifecycle reserved": {
			domain.AutonomyConfig{Mode: domain.AutonomyOn, Reserved: lifecycle, ReservedExplicit: true}, false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			project := promptProject{ID: "shop", Repo: "o/shop", Autonomy: tc.autonomy}
			for _, v2 := range []bool{false, true} {
				got := buildSystemPromptText(systemPromptConfig{Role: sessionPromptRoleOrchestrator, V2: v2, Project: project})
				_, after, found := strings.Cut(got, instructionTrustGuard+"\n\n")
				if !found {
					t.Fatalf("v2=%v: nothing follows the trust section", v2)
				}
				first, rest, _ := strings.Cut(after, "\n\n")
				if !strings.HasPrefix(first, ask) || !strings.Contains(first, "`--ref "+domain.GoalStaffingDecisionReference+"`") {
					t.Errorf("v2=%v: the trust section is not followed by the ask-first rule:\n%s", v2, after)
				}
				if strings.HasPrefix(rest, exempt) != tc.exempt || strings.Contains(got, exempt) != tc.exempt {
					t.Errorf("v2=%v: exception directly after the rule = %v, want %v:\n%s", v2, !tc.exempt, tc.exempt, after)
				}

				for _, worker := range []systemPromptConfig{
					{Role: sessionPromptRoleWorker, V2: v2, Project: project},
					{Role: sessionPromptRoleWorker, V2: v2, Project: project, OrchestratorSessionID: "shop-1"},
					{Role: sessionPromptRoleWorker, V2: v2, Project: project, Standalone: true},
				} {
					if prompt := buildSystemPromptText(worker); strings.Contains(prompt, ask) || strings.Contains(prompt, exempt) {
						t.Errorf("v2=%v: a worker got the team-request rule", v2)
					}
				}
			}
		})
	}
}
