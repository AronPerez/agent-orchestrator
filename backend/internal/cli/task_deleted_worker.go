package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// combinedDeliveryPrefix starts the id of a message that delivers reports with other events.
const combinedDeliveryPrefix = "delivery:"

func sessionGone(err error) bool {
	var apiErr apiResponseError
	return errors.As(err, &apiErr) && apiErr.ErrorBody.Code == "SESSION_NOT_FOUND"
}

// deletedWorker is the reading the goal's record kept of a worker that was
// permanently deleted. It finds none when the worker still exists, when the
// record never read it, or when the record cannot be read.
func (c *commandContext) deletedWorker(ctx context.Context, project, worker string, cause error) (taskResult, bool) {
	if !sessionGone(cause) {
		return taskResult{}, false
	}
	var got struct {
		Swarms []domain.Swarm `json:"swarms"`
	}
	query := url.Values{"projectId": {project}, "workerSessionId": {worker}}
	if err := c.getJSON(ctx, "swarms?"+query.Encode(), &got); err != nil {
		return taskResult{}, false
	}
	for _, swarm := range got.Swarms {
		for _, kept := range swarm.Workers {
			if string(kept.SessionID) == worker && !kept.Reused {
				return keptReading(kept)
			}
		}
	}
	return taskResult{}, false
}

func keptReading(kept domain.SwarmWorker) (taskResult, bool) {
	switch {
	case kept.State == domain.SwarmWorkerFinished:
		return taskResult{Status: taskStatusDone}, true
	case kept.State == domain.SwarmWorkerStopped:
		// The record keeps no reason for a stop, and only an archived session can be deleted.
		return taskResult{Status: taskStatusFailed, Reason: fmt.Sprintf("session %s was archived before the task finished", kept.SessionID)}, true
	case kept.State == domain.SwarmWorkerFailed && kept.Reason != "":
		return taskResult{Status: taskStatusFailed, Reason: kept.Reason}, true
	}
	return taskResult{}, false
}

// deletedReports finds, in the orchestrator's chat, the reports that were deleted
// with the workers that sent them. reports are the ones still kept.
func (c *commandContext) deletedReports(ctx context.Context, conv *taskConversation, workers []string, reports []taskReport) []taskReport {
	var found []taskReport
	for _, worker := range workers {
		if slices.ContainsFunc(reports, func(r taskReport) bool { return r.SessionID == worker }) {
			continue
		}
		var taken []taskReport
		for _, msg := range conv.Messages {
			i := conv.findTurn(msg.TurnID)
			if i >= 0 && conv.Turns[i].ErrorMessage != domain.TurnErrorNeverDelivered && msg.carriesReportOf(worker) {
				taken = append(taken, taskReport{SessionID: worker, DeliveryState: "acknowledged", DeliveredTurnID: msg.TurnID})
			}
		}
		if len(taken) == 0 {
			continue
		}
		if _, err := c.fetchTaskSession(ctx, worker); sessionGone(err) {
			found = append(found, taken...)
		}
	}
	return found
}

// carriesReportOf reports a message the service delivered a report of worker in.
func (msg taskMessage) carriesReportOf(worker string) bool {
	text := msg.Text
	if !strings.HasPrefix(msg.ClientMessageID, reportDeliveryPrefix) && !strings.HasPrefix(msg.ClientMessageID, combinedDeliveryPrefix) {
		_, text, _ = strings.Cut(text, workerReportOpen)
	}
	return msg.Role == "user" && slices.ContainsFunc(strings.Split(text, "\n"), func(line string) bool {
		return reportHeadingOf(line, worker)
	})
}

// reportHeading is the line that names a report's sender, as the report service
// writes it: "[done] sender", or "sender:" over the reports of one worker.
var reportHeading = regexp.MustCompile(`^(?:\[[a-z_]+\] (.+?)(?: \(repeated \d+ times\))?|(.+):)$`)

func reportHeadingOf(line, worker string) bool {
	heading := reportHeading.FindStringSubmatch(line)
	if heading == nil {
		return false
	}
	sender := heading[1] + heading[2]
	return strings.HasSuffix(sender, " (hidden routine worker "+worker+")") ||
		strings.HasPrefix(sender, "[") && strings.Contains(sender, "](ao://sessions/") && strings.HasSuffix(sender, "/"+url.PathEscape(worker)+")")
}
