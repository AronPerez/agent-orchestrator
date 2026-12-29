package cli

import (
	"context"
	"net/url"
	"slices"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// recordsStarting lists the records of the goals that started worker, none when
// they cannot be read.
func (c *commandContext) recordsStarting(ctx context.Context, project, worker string) []domain.Swarm {
	var got struct {
		Swarms []domain.Swarm `json:"swarms"`
	}
	query := url.Values{"projectId": {project}, "workerSessionId": {worker}}
	if err := c.getJSON(ctx, "swarms?"+query.Encode(), &got); err != nil {
		return nil
	}
	return got.Swarms
}

// endedAsDone returns when the record of a finished goal ended as done, to the
// second, as a chat's times are. It is zero when the goal went on since.
func (c *commandContext) endedAsDone(ctx context.Context, project string, conv *taskConversation, eval taskEvaluation) time.Time {
	if !eval.readsQueue || eval.status != taskStatusDone {
		return time.Time{}
	}
	for _, worker := range eval.spawned {
		for _, record := range c.recordsStarting(ctx, project, worker) {
			if record.TurnID != eval.goal {
				continue
			}
			if record.State != domain.SwarmDone || record.EndedAt == nil {
				return time.Time{}
			}
			eval.ended = record.EndedAt.Truncate(time.Second)
			if conv.wentOn(eval) {
				return time.Time{}
			}
			return eval.ended
		}
	}
	return time.Time{}
}

// wentOn reports that a goal went on after its record ended: a turn of its own
// started, or its agent woke by itself and started or queued a worker for it. One
// in that same second counts as after.
func (conv *taskConversation) wentOn(eval taskEvaluation) bool {
	if eval.ended.IsZero() {
		return false
	}
	return !eval.lastQueued.Before(eval.ended) ||
		slices.ContainsFunc(eval.turns, func(turn string) bool { return conv.startedSince(turn, eval.ended) }) ||
		slices.ContainsFunc(conv.Activities, func(act taskActivity) bool {
			return !act.CreatedAt.Before(eval.ended) && slices.Contains(eval.turns, detailString(act.Detail, "originTurnId"))
		})
}

func (conv *taskConversation) startedSince(turnID string, at time.Time) bool {
	i := conv.findTurn(turnID)
	return i >= 0 && conv.Turns[i].StartedAt != nil && !conv.Turns[i].StartedAt.Before(at)
}

// reportsOf keeps the reports made by the time the goal's record ended. If one of
// them reached the orchestrator only later, or not yet, the goal went on with it:
// every report counts, and still is zero. A deleted worker's report is known only
// from the chat and has no time of its own, so its turn's start stands in for it:
// one that was made before the end and delivered in a later second is left out.
func (conv *taskConversation) reportsOf(reports []taskReport, ended time.Time) (kept []taskReport, still time.Time) {
	if ended.IsZero() {
		return reports, ended
	}
	for _, r := range reports {
		made := r.CreatedAt
		if i := conv.findTurn(r.DeliveredTurnID); made.IsZero() && i >= 0 && conv.Turns[i].StartedAt != nil {
			made = *conv.Turns[i].StartedAt
		}
		undelivered := r.DeliveryState == "pending" || r.DeliveryState == "claimed" || conv.startedSince(r.DeliveredTurnID, ended)
		switch {
		case made.Truncate(time.Second).After(ended):
		case undelivered:
			return reports, time.Time{}
		default:
			kept = append(kept, r)
		}
	}
	return kept, ended
}
