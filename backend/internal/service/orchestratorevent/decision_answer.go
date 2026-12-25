package orchestratorevent

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// DecisionArrived counts an answer or dismissal of a decision call, which an orchestrator has had since at, as the
// user's reply: it closes what waited for one, as their message would. It carries no repo note.
func (o *Outcomes) DecisionArrived(ctx context.Context, id domain.SessionID, at time.Time) {
	if !o.v2(ctx) {
		return
	}
	rec, ok, err := o.d.Store.GetSession(ctx, id)
	if err != nil {
		o.d.Logger.Warn("orchestrator session on decision answer", "sessionID", id, "error", err)
		return
	}
	if !ok || rec.Kind != domain.KindOrchestrator || rec.ProjectID == "" {
		return
	}
	if err := o.userEvent(ctx, rec.ProjectID, at, domain.FollowUpUserReplied, domain.FollowUpQuestionAnswered); err != nil {
		o.d.Logger.Warn("orchestrator user follow-ups on decision answer", "sessionID", id, "error", err)
	}
}
