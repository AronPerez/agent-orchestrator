package cli

import (
	"context"
	"errors"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// workerStatus reads one worker as a task reads the workers it started,
// terminal sessions included.
func (c *commandContext) workerStatus(ctx context.Context, sessionID string) (domain.TaskStatus, error) {
	obs := c.observeTask(ctx, taskID{session: sessionID, latest: true})
	res := obs.result
	if obs.readFailed || refusedByGrant(res.cause) {
		if res.cause != nil {
			return domain.TaskStatus{}, res.cause
		}
		return domain.TaskStatus{}, errors.New(res.Reason)
	}
	return domain.TaskStatus{Status: res.Status, Reason: res.Reason, TurnID: obs.turnID, SessionIDs: res.SessionIDs}, nil
}
