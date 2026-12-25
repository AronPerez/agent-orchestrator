package domain

import "context"

// GoalStaffingDecisionReference marks the call an orchestrator raises before it starts a team another session asked for.
const GoalStaffingDecisionReference = "goal-staffing"

// StaleDecisionAnswerPrefix starts the line that tells a session to start nothing; task status reads it too.
const StaleDecisionAnswerPrefix = "This answer is stale: "

// IsGoalStaffingCall reports whether a call asks to start a team: its second option is "do not start".
func IsGoalStaffingCall(p DecisionRaisedPayload) bool {
	return p.Reference == GoalStaffingDecisionReference && len(p.Options) == 2
}

// StaffingReader returns the team requests raised from any of turnIDs, and those among callIDs.
type StaffingReader func(ctx context.Context, turnIDs, callIDs []string) ([]StaffingCall, error)

// StaffingCall is a team request and the answer entries already sent to a session.
type StaffingCall struct {
	Call              DecisionCall
	DeliveredEntryIDs []string
}
