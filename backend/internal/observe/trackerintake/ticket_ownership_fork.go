package trackerintake

import "github.com/aoagents/agent-orchestrator/backend/internal/domain"

func (o *Observer) logHeldTicketOwners(sessions []domain.SessionRecord, pending []domain.TrackerIntakePendingClaim, handled []domain.TrackerIntakeHandledRecord, project domain.ProjectID) {
	if o.heldOwners == nil {
		o.heldOwners = make(map[string]domain.ProjectID)
	}
	held := make(map[string]bool)
	for _, owner := range domain.TrackerIntakeOwnerships(sessions, pending, handled, project) {
		if (!owner.Pending && owner.Recovery.Failed == "") || !owner.HoldsCapacity() {
			continue
		}
		key := string(project) + "\x00" + string(owner.IssueID) + "\x00" + string(owner.SessionID)
		held[key] = true
		if _, logged := o.heldOwners[key]; !logged {
			o.logger.Info("tracker intake: holding unresolved ticket owner", "project", project, "ticket", owner.IssueID, "sessionID", owner.SessionID)
			o.heldOwners[key] = project
		}
	}
	for key, p := range o.heldOwners {
		if p == project && !held[key] {
			delete(o.heldOwners, key)
		}
	}
}
