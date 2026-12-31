package orchestratorevent

import (
	"context"
	"fmt"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
)

type toldFollowUpStore interface {
	FollowUpsToldInTurn(ctx context.Context, turnID string, savedAt time.Time) ([]domain.OrchestratorFollowUp, error)
}

// ToldEvents names the due events that went out in the message of turnID, saved at
// savedAt, and are marked since. They have the key that DueEvents gave them, and
// neither a text nor anything left to mark.
func (f *Filter) ToldEvents(ctx context.Context, turnID string, savedAt time.Time) ([]reportsvc.DueEvent, error) {
	store, ok := f.store.(toldFollowUpStore)
	if !ok {
		return nil, nil
	}
	followUps, err := store.FollowUpsToldInTurn(ctx, turnID, savedAt)
	if err != nil {
		return nil, err
	}
	events := make([]reportsvc.DueEvent, len(followUps))
	for i, followUp := range followUps {
		events[i].Key = "follow_up:" + followUp.ID
		if followUp.ForUser() { // Marking it counted one more attempt.
			events[i].Key += fmt.Sprintf(":%d", followUp.Attempts-1)
		}
	}
	return events, nil
}
