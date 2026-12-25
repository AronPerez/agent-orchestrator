package orchestratorevent

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// ReplyCatchUp updates the follow-ups a stored reply answers, as Outcomes.CatchUpReplies does.
type ReplyCatchUp func(ctx context.Context, projectID domain.ProjectID) error

// CatchUpReplies updates the follow-ups still waiting on a reply the chat already has, in one project or in all of
// them. The update made as a reply arrives runs once: it can fail, or the process can stop before it does. Anything
// that fires a follow-up with the user runs this first.
func (o *Outcomes) CatchUpReplies(ctx context.Context, projectID domain.ProjectID) error {
	if !o.v2(ctx) {
		return nil
	}
	open, err := o.d.Store.ListOpenUserFollowUps(ctx)
	if err != nil {
		return err
	}
	read := map[domain.ProjectID]bool{}
	var errs []error
	for _, f := range open {
		if (projectID != "" && f.ProjectID != projectID) || read[f.ProjectID] || !awaitsReply(f) {
			continue
		}
		read[f.ProjectID] = true
		at, replied, err := o.d.Store.LatestUserReplyAt(ctx, f.ProjectID)
		if err == nil && replied {
			err = o.userEvent(ctx, f.ProjectID, at, domain.FollowUpUserReplied, domain.FollowUpQuestionAnswered)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// awaitsReply reports a follow-up with the user that a reply would still close or fire.
func awaitsReply(f domain.OrchestratorFollowUp) bool {
	if f.MatchEvent != domain.FollowUpUserReplied && f.MatchEvent != domain.FollowUpQuestionAnswered {
		return false
	}
	return f.FireMode == domain.FollowUpUnlessEventBy || f.DueAt.IsZero()
}
