package orchestratorevent

import "github.com/aoagents/agent-orchestrator/backend/internal/domain"

// wakeKind is the kind the wake rules judge a report by. A stall alert has no state, and wakes as a stuck report does.
func wakeKind(rec domain.ReportRecord, kind domain.OrchestratorEventKind) domain.OrchestratorEventKind {
	if rec.IsStallAlert() {
		return domain.OrchestratorEventStuck
	}
	return kind
}
