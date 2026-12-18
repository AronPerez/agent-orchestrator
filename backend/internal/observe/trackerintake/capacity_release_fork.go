package trackerintake

import (
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func trackerIntakeReservedGenerationReleased(recovery domain.TrackerIntakeRecoveryReservation) bool {
	return (strings.TrimSpace(recovery.RuntimeLaunchID) == "" || strings.TrimSpace(recovery.RuntimeLaunchID) == strings.TrimSpace(recovery.ReleasedRuntimeLaunchID)) &&
		(strings.TrimSpace(recovery.ControllerGeneration) == "" || strings.TrimSpace(recovery.ControllerGeneration) == strings.TrimSpace(recovery.ReleasedControllerGeneration))
}
