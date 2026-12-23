package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// taskQueue is what a task's turns left in the backlog with no worker to read.
type taskQueue struct {
	waiting int
	failure string
}

func (c *commandContext) addQueuedWork(ctx context.Context, sess taskSession, eval *taskEvaluation) error {
	eval.queue = taskQueue{}
	if !eval.readsQueue || c.onCloud() {
		return nil
	}
	tasks, err := c.readQueuedTasks(ctx, eval.turns)
	if err != nil {
		return fmt.Errorf("read the backlog: %w", err)
	}
	for _, task := range tasks {
		current := slices.Contains(eval.current, task.OriginTurnID)
		switch domain.BacklogTaskStatus(task.Status) {
		case domain.BacklogQueued, domain.BacklogStarting:
			eval.queue.waiting++
		case domain.BacklogRunning, domain.BacklogFinished:
			worker := task.SessionID
			if worker == "" || worker == sess.ID {
				continue
			}
			if !slices.Contains(eval.spawned, worker) {
				eval.spawned = append(eval.spawned, worker)
			}
			if current && !slices.Contains(eval.spawnedNow, worker) {
				eval.spawnedNow = append(eval.spawnedNow, worker)
			}
		case domain.BacklogFailed, domain.BacklogExpired:
			if current && eval.queue.failure == "" {
				eval.queue.failure = fmt.Sprintf("backlog task %s %s: %s", task.ID, task.Status, task.ErrorMessage)
			}
		case domain.BacklogRemoved:
		}
	}
	return nil
}

// A host that ignores the filter returns other turns' tasks, so stop paging it.
func (c *commandContext) readQueuedTasks(ctx context.Context, turns []string) ([]backlogTaskDTO, error) {
	query := url.Values{"originTurnId": turns}
	var tasks []backlogTaskDTO
	for offset := int64(0); ; {
		var page backlogListDTO
		if err := c.getJSON(ctx, "backlog?"+query.Encode(), &page); err != nil {
			if hostLacksBacklog(err) {
				return nil, nil
			}
			return nil, err
		}
		unfiltered := false
		for _, task := range page.Tasks {
			if slices.Contains(turns, task.OriginTurnID) {
				tasks = append(tasks, task)
			} else {
				unfiltered = true
			}
		}
		if unfiltered || page.NextOffset == nil || *page.NextOffset <= offset {
			return tasks, nil
		}
		offset = *page.NextOffset
		query.Set("offset", strconv.FormatInt(offset, 10))
	}
}

// The backlog has no grant-catalog entry, so every agent token is refused it.
func hostLacksBacklog(err error) bool {
	var apiErr apiResponseError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.StatusCode {
	case http.StatusNotFound, http.StatusNotImplemented:
		return true
	}
	return apiErr.ErrorBody.Code == "GRANT_REFUSED" && apiErr.ErrorBody.Details["reason"] == access.ReasonCatalog
}
