package automation

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// heldByLastWorker ends or gives back a worker's run that would start an agent
// beside the last run's, which may still run although its session reads stopped.
// Calls that start fresh may overlap, so they are not held.
func (s *Service) heldByLastWorker(ctx context.Context, store schedulerStore, definition domain.Automation, run domain.AutomationRun, now time.Time) (bool, error) {
	id, _, err := store.LatestAutomationRunSessionID(ctx, definition.ID)
	last, found, readErr := store.GetSession(ctx, id)
	err = errors.Join(err, readErr)
	end, message := store.FailAutomationRun, lastRunNotClosedMessage
	switch _, frequent := runInterval(definition.RRuleText, definition.Timezone); {
	case definition.Trigger == domain.AutomationTriggerCall && !definition.ContinueSession,
		err == nil && (!found || last.IsTerminated || ownerChanged(definition, last) || !s.spawner.StoppedAgentMayRun(last)):
		return false, nil
	case err != nil && run.Manual && ctx.Err() == nil:
		message = runError(err)
	case err != nil:
		end, message = store.ReleaseAutomationRun, runError(err)
	case frequent && !run.Manual:
		end, message = store.SkipAutomationRun, skippedBusy
	}
	_, endErr := end(context.WithoutCancel(ctx), run.ID, message, now)
	return true, errors.Join(err, endErr)
}
