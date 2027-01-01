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
	// hidden marks a queue the caller may not list: only its state is reported.
	hidden bool
}

func (q *taskQueue) wait(hidden bool) {
	q.waiting++
	q.hidden = q.hidden || hidden
}

func (q taskQueue) working() string {
	if q.hidden {
		return "queued work"
	}
	return fmt.Sprintf("%d queued worker(s)", q.waiting)
}

func (c *commandContext) addQueuedWork(ctx context.Context, sess taskSession, eval *taskEvaluation) error {
	eval.queue = taskQueue{}
	if !eval.readsQueue || c.onCloud() {
		return nil
	}
	tasks, hidden, err := c.readQueuedTasks(ctx, eval.turns)
	if err != nil {
		return err
	}
	for _, task := range tasks {
		if task.CreatedAt.Before(eval.takenAt) {
			continue
		}
		if domain.BacklogTaskStatus(task.Status) != domain.BacklogRemoved && task.CreatedAt.After(eval.lastQueued) {
			eval.lastQueued = task.CreatedAt
		}
		current := slices.Contains(eval.current, task.OriginTurnID)
		switch domain.BacklogTaskStatus(task.Status) {
		case domain.BacklogQueued, domain.BacklogStarting:
			eval.queue.wait(hidden)
		case domain.BacklogRunning, domain.BacklogFinished:
			worker := task.SessionID
			if worker == "" || worker == sess.ID {
				continue
			}
			// The goal's own project is covered by the grant that let the
			// caller read the goal; a worker elsewhere may not be.
			if hidden && task.ProjectID != sess.ProjectID {
				if _, err := c.fetchTaskSession(ctx, worker); refusedByGrant(err) {
					if domain.BacklogTaskStatus(task.Status) == domain.BacklogRunning {
						eval.queue.wait(true)
					}
					continue
				}
			}
			if !slices.Contains(eval.spawned, worker) {
				eval.spawned = append(eval.spawned, worker)
			}
			if current && !slices.Contains(eval.spawnedNow, worker) {
				eval.spawnedNow = append(eval.spawnedNow, worker)
			}
		case domain.BacklogFailed, domain.BacklogExpired:
			switch {
			case !current || eval.queue.failure != "":
			case hidden:
				eval.queue.failure, eval.queue.hidden = "a queued worker did not start", true
			default:
				eval.queue.failure = fmt.Sprintf("backlog task %s %s: %s", task.ID, task.Status, task.ErrorMessage)
			}
		case domain.BacklogRemoved:
		}
	}
	return nil
}

// readQueuedTasks reads the tasks turns queued. hidden reports that the caller
// may not list the backlog and the service read it for them.
func (c *commandContext) readQueuedTasks(ctx context.Context, turns []string) (tasks []backlogTaskDTO, hidden bool, err error) {
	query := url.Values{"originTurnId": turns}
	for offset := int64(0); ; {
		var page backlogListDTO
		if err := c.getJSON(ctx, "backlog?"+query.Encode(), &page); err != nil {
			switch {
			case c.queue != nil && refusedByCatalog(err):
				if tasks, err = c.serviceQueuedTasks(ctx, turns); err != nil {
					err = fmt.Errorf("read the backlog: %w", err)
				}
				return tasks, true, err
			case c.routeErr != nil && refusedByCatalog(err):
				// The service was asked first and failed, so this refusal
				// says nothing about the queue.
				return nil, false, c.routeErr
			case hostLacksRoute(err):
				return nil, false, nil
			}
			return nil, false, fmt.Errorf("read the backlog: %w", err)
		}
		// A host that ignores the filter returns other turns' tasks, so stop paging it.
		unfiltered := false
		for _, task := range page.Tasks {
			if slices.Contains(turns, task.OriginTurnID) {
				tasks = append(tasks, task)
			} else {
				unfiltered = true
			}
		}
		if unfiltered || page.NextOffset == nil || *page.NextOffset <= offset {
			return tasks, false, nil
		}
		offset = *page.NextOffset
		query.Set("offset", strconv.FormatInt(offset, 10))
	}
}

// serviceQueuedTasks copies only what a status needs: a caller that may not
// list the backlog never gets a queued name, brief, id or launch error.
func (c *commandContext) serviceQueuedTasks(ctx context.Context, turns []string) ([]backlogTaskDTO, error) {
	queued, err := c.queue(ctx, turns)
	if err != nil {
		return nil, err
	}
	var tasks []backlogTaskDTO
	for _, task := range queued {
		// As for the HTTP read: with no turns to filter by, the store lists
		// every project's tasks.
		if !slices.Contains(turns, task.OriginTurnID) {
			continue
		}
		dto := backlogTaskDTO{ProjectID: string(task.ProjectID), Status: string(task.Status), OriginTurnID: task.OriginTurnID, CreatedAt: task.CreatedAt}
		if task.SessionID != nil {
			dto.SessionID = string(*task.SessionID)
		}
		tasks = append(tasks, dto)
	}
	return tasks, nil
}

// The backlog has no grant-catalog entry, so every agent token is refused it.
func refusedByCatalog(err error) bool {
	var apiErr apiResponseError
	return errors.As(err, &apiErr) && apiErr.ErrorBody.Code == "GRANT_REFUSED" && apiErr.ErrorBody.Details["reason"] == access.ReasonCatalog
}

// hostLacksRoute reports a host that does not serve the read to this caller.
func hostLacksRoute(err error) bool {
	var apiErr apiResponseError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.StatusCode {
	case http.StatusNotFound, http.StatusNotImplemented:
		return true
	}
	return refusedByCatalog(err)
}
