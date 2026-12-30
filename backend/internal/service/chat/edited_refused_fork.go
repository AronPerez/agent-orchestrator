package chat

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
)

// gaveReportsBack is asked under sendMu: a refused message has failed a moment
// before its reports are put back.
func (c *Controller) gaveReportsBack(ctx context.Context, turnID string) (bool, error) {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	return c.store.TurnGaveReportsBack(ctx, turnID)
}

// editWithoutReports is the text of an edit of original, whose reports go with
// another message.
func editWithoutReports(edited, original string) string {
	return domain.TypedText(edited) + reportsvc.WithoutReports(original[len(domain.TypedText(original)):])
}
