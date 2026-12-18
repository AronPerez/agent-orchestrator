package domain

import (
	"reflect"
	"strings"
)

// TrackerIntakeStoppedOwner identifies an exact runtime or controller whose stop was verified.
type TrackerIntakeStoppedOwner struct {
	HandleID   string `json:"handleId,omitempty"`
	LaunchID   string `json:"launchId,omitempty"`
	Controller string `json:"controllerGeneration,omitempty"`
}

// HasStoppedOwner checks one exact completed owner.
func (r TrackerIntakeRecoveryReservation) HasStoppedOwner(handle, launch, controller string) bool {
	for _, p := range r.CompletedOwners {
		if controller != "" && p.Controller == controller && p.HandleID == "" && p.LaunchID == "" {
			return true
		}
		if controller == "" && handle != "" && launch != "" && p.Controller == "" && p.HandleID == handle && p.LaunchID == launch {
			return true
		}
	}
	return false
}

// HasStoppedAgent checks exact agent stop evidence independently of host ownership.
func (r TrackerIntakeRecoveryReservation) HasStoppedAgent(handle, launch, controller string) bool {
	if r.HasStoppedOwner(handle, launch, controller) {
		return true
	}
	for _, p := range r.StoppedAgents {
		if controller == "" && handle != "" && launch != "" && p.Controller == "" && p.HandleID == handle && p.LaunchID == launch {
			return true
		}
	}
	return false
}

// TrackerIntakeOwner identifies one possible runtime or controller.
type TrackerIntakeOwner struct {
	HandleID   string
	LaunchID   string
	Controller string
	Unknown    bool
	Stopped    bool
	Released   bool
}

// TrackerIntakeOwnership combines a ticket reservation and its session row.
type TrackerIntakeOwnership struct {
	ProjectID     ProjectID
	IssueID       IssueID
	SessionID     SessionID
	Pending       bool
	Recovery      TrackerIntakeRecoveryReservation
	Session       *SessionRecord
	RecoveryState string
}

// RequiresResourceProof retains stopped-agent claims until their hosts are settled.
func (o TrackerIntakeOwnership) RequiresResourceProof() bool {
	return o.Pending || o.Recovery.Failed != "" || len(o.Recovery.StoppedAgents) > 0
}

// Owners retains each runtime and controller until its exact proof releases it.
func (o TrackerIntakeOwnership) Owners() []TrackerIntakeOwner { return o.trackerOwners(false) }

func (o TrackerIntakeOwnership) trackerOwners(legacy bool) []TrackerIntakeOwner {
	r := o.Recovery
	owners := make([]TrackerIntakeOwner, 0, len(r.RuntimeHandleIDs)+3)
	legacyRelease := r.RuntimeLaunchID != "" && len(r.RuntimeHandleIDs) == 1 && r.RuntimeTeardownHandleID == "" && r.RuntimeTeardownLaunchID == "" && !r.RuntimeTeardownReservationOnly && r.CapacityReleased && r.ReleasedRuntimeLaunchID == "" && len(r.ReleasedRuntimeHandleIDs) == 0 && r.RuntimeTeardownCompletedLaunchID == "" && len(r.RuntimeTeardownCompletedHandleIDs) == 0 && r.ReleasedControllerGeneration == "" && o.Session != nil && o.Session.Metadata.RuntimeHandleID == "" && o.Session.Metadata.RuntimeLaunchID == "" && o.Session.Metadata.ControllerGeneration == "" && !r.ControllerPossible && r.ControllerGeneration == ""
	identityMatches := o.Session != nil && o.Session.ID == o.SessionID && o.Session.ProjectID == o.ProjectID && o.Session.IssueID == o.IssueID
	if o.Session != nil && !identityMatches {
		owners = append(owners, TrackerIntakeOwner{Unknown: true})
	}
	rowStopped := identityMatches && r.Failed != "" && NormalizeSessionMode(o.Session.Mode) != SessionModeChat && o.Session.Activity.State == ActivityExited && o.Session.RuntimeReleased()
	legacyRowRelease := identityMatches && r.CapacityReleased && r.ReleasedRuntimeLaunchID != "" && len(r.ReleasedRuntimeHandleIDs) == 0 && r.RuntimeTeardownHandleID == "" && r.RuntimeTeardownLaunchID == "" && r.RuntimeTeardownCompletedLaunchID == "" && len(r.RuntimeTeardownCompletedHandleIDs) == 0 && !r.RuntimeTeardownReservationOnly && !r.ControllerPossible && r.ControllerGeneration == "" && r.ReleasedControllerGeneration == "" && o.Session.Metadata.ControllerGeneration == "" && strings.TrimSpace(o.Session.Metadata.RuntimeLaunchID) == strings.TrimSpace(r.ReleasedRuntimeLaunchID) && ((r.RuntimeLaunchID == "" && len(r.RuntimeHandleIDs) == 0) || (strings.TrimSpace(r.RuntimeLaunchID) == strings.TrimSpace(r.ReleasedRuntimeLaunchID) && len(r.RuntimeHandleIDs) == 1 && strings.TrimSpace(o.Session.Metadata.RuntimeHandleID) != "" && strings.TrimSpace(r.RuntimeHandleIDs[0]) == strings.TrimSpace(o.Session.Metadata.RuntimeHandleID)))
	addRuntime := func(handle, launch string, stopped bool) {
		handle, launch = strings.TrimSpace(handle), strings.TrimSpace(launch)
		released := r.HasStoppedOwner(handle, launch, "") || (legacy && (stopped || legacyRelease || (launch != "" && launch == strings.TrimSpace(r.RuntimeTeardownCompletedLaunchID) && trackerOwnerHandle(r.RuntimeTeardownCompletedHandleIDs, handle))))
		if legacy && r.CapacityReleased && launch != "" && launch == strings.TrimSpace(r.ReleasedRuntimeLaunchID) && (trackerOwnerHandle(r.ReleasedRuntimeHandleIDs, handle) || (legacyRowRelease && strings.TrimSpace(o.Session.Metadata.RuntimeHandleID) == handle)) {
			released = true
		}
		owner := TrackerIntakeOwner{HandleID: handle, LaunchID: launch, Unknown: handle == "" || launch == "", Stopped: r.HasStoppedAgent(handle, launch, ""), Released: released}
		for i, prior := range owners {
			if prior.HandleID == handle && prior.LaunchID == launch && prior.Controller == "" {
				owners[i].Released = prior.Released || released
				owners[i].Stopped = prior.Stopped || owner.Stopped
				return
			}
		}
		owners = append(owners, owner)
	}
	addController := func(generation string) {
		generation = strings.TrimSpace(generation)
		for _, prior := range owners {
			if generation != "" && prior.Controller == generation {
				return
			}
		}
		owners = append(owners, TrackerIntakeOwner{Controller: generation, Stopped: r.HasStoppedAgent("", "", generation), Unknown: generation == "", Released: r.HasStoppedOwner("", "", generation) || (legacy && r.CapacityReleased && generation != "" && generation == strings.TrimSpace(r.ReleasedControllerGeneration))})
	}
	for _, handle := range r.RuntimeHandleIDs {
		stopped := false
		if o.Session != nil {
			stopped = rowStopped && strings.TrimSpace(o.Session.Metadata.RuntimeLaunchID) == strings.TrimSpace(r.RuntimeLaunchID) && strings.TrimSpace(o.Session.Metadata.RuntimeHandleID) == strings.TrimSpace(handle)
		}
		addRuntime(handle, r.RuntimeLaunchID, stopped)
	}
	if len(r.RuntimeHandleIDs) == 0 && strings.TrimSpace(r.RuntimeLaunchID) != "" {
		if identityMatches && o.Session.Metadata.RuntimeLaunchID == r.RuntimeLaunchID && o.Session.Metadata.RuntimeHandleID != "" {
			addRuntime(o.Session.Metadata.RuntimeHandleID, r.RuntimeLaunchID, false)
		} else {
			addRuntime("", r.RuntimeLaunchID, false)
		}
	}
	if r.RuntimeTeardownHandleID != "" || r.RuntimeTeardownLaunchID != "" {
		addRuntime(r.RuntimeTeardownHandleID, r.RuntimeTeardownLaunchID, false)
	}
	if r.ControllerPossible || strings.TrimSpace(r.ControllerGeneration) != "" {
		addController(r.ControllerGeneration)
	}
	if o.Session != nil {
		s := o.Session
		if s.Metadata.RuntimeHandleID != "" || s.Metadata.RuntimeLaunchID != "" {
			covered := s.Metadata.RuntimeHandleID == "" && s.Metadata.RuntimeLaunchID == r.RuntimeLaunchID && len(r.RuntimeHandleIDs) > 0
			if !covered {
				addRuntime(s.Metadata.RuntimeHandleID, s.Metadata.RuntimeLaunchID, rowStopped)
			}
		}
		if strings.TrimSpace(s.Metadata.ControllerGeneration) != "" {
			addController(s.Metadata.ControllerGeneration)
		} else if NormalizeSessionMode(s.Mode) == SessionModeChat && (s.Metadata.RuntimeHandleID != "" || s.Metadata.RuntimeLaunchID != "" || s.Metadata.ProviderConversationID != "") {
			owners = append(owners, TrackerIntakeOwner{Unknown: true})
		}
	}
	for _, h := range r.ReleasedRuntimeHandleIDs {
		if r.ReleasedRuntimeLaunchID != "" {
			addRuntime(h, r.ReleasedRuntimeLaunchID, false)
		}
	}
	for _, h := range r.RuntimeTeardownCompletedHandleIDs {
		if r.RuntimeTeardownCompletedLaunchID != "" {
			addRuntime(h, r.RuntimeTeardownCompletedLaunchID, false)
		}
	}
	if r.ReleasedControllerGeneration != "" {
		addController(r.ReleasedControllerGeneration)
	}
	for _, proofs := range [][]TrackerIntakeStoppedOwner{r.StoppedAgents, r.CompletedOwners} {
		for _, proof := range proofs {
			if proof.Controller != "" {
				addController(proof.Controller)
			} else if proof.HandleID != "" && proof.LaunchID != "" {
				addRuntime(proof.HandleID, proof.LaunchID, false)
			}
		}
	}
	for _, launch := range []string{r.ReleasedRuntimeLaunchID, r.RuntimeTeardownCompletedLaunchID} {
		if strings.TrimSpace(launch) == "" {
			continue
		}
		named := false
		for _, owner := range owners {
			if owner.Controller == "" && owner.LaunchID == strings.TrimSpace(launch) {
				named = true
			}
		}
		if !named {
			addRuntime("", launch, false)
		}
	}
	legacyEmptyRelease := legacy && identityMatches && r.CapacityReleased && r.ReleasedRuntimeLaunchID == "" && len(r.ReleasedRuntimeHandleIDs) == 0 && r.ReleasedControllerGeneration == "" && r.RuntimeTeardownCompletedLaunchID == "" && len(r.RuntimeTeardownCompletedHandleIDs) == 0 && !r.RelaunchPublished && !r.RuntimeTeardownReservationOnly
	if len(owners) == 0 && (r.DeliveryPossible || r.RelaunchPublished || r.RuntimeTeardownReservationOnly) && !legacyEmptyRelease {
		owners = append(owners, TrackerIntakeOwner{Unknown: true})
	}
	return owners
}

// HoldsCapacity counts unresolved ownership once per session.
func (o TrackerIntakeOwnership) HoldsCapacity() bool {
	if !o.Pending && o.Recovery.Failed == "" && len(o.Recovery.StoppedAgents) == 0 {
		if o.Session == nil || o.Session.IsTerminated {
			return false
		}
		if !o.Recovery.CapacityReleased {
			return true
		}
	}
	legacyAccounting := o.Recovery.Failed == "" && len(o.Recovery.StoppedAgents) == 0 && (!o.Pending || ((o.Session == nil || !o.Session.RuntimeReleased()) && (len(o.Recovery.ReleasedRuntimeHandleIDs) > 0 || (o.Session != nil && o.Session.Metadata.RuntimeHandleID == "" && (o.Recovery.ReleasedRuntimeLaunchID == "" || (o.Session.Activity.State == ActivityActive && o.Session.Metadata.RuntimeLaunchID == o.Recovery.ReleasedRuntimeLaunchID))))))
	owners := o.trackerOwners(legacyAccounting)
	for _, owner := range owners {
		if !owner.Released && !owner.Stopped {
			return true
		}
	}
	if len(owners) > 0 || o.Recovery.CapacityReleased {
		return false
	}
	if o.Pending {
		return true
	}
	return o.Recovery.Failed == "" && o.Session != nil && !o.Session.IsTerminated
}

// CanDiscardSeed permits deletion only without resources or workspace reservations.
func (o TrackerIntakeOwnership) CanDiscardSeed() bool {
	if o.Session == nil || o.Session.Metadata.WorkspacePath != "" {
		return false
	}
	if !o.Recovery.CleanupConfirmed && (o.Recovery.WorkspacePath != "" || o.Recovery.WorkspaceRepoPath != "" || o.Recovery.WorkspaceCreationIntent) {
		return false
	}
	for _, owner := range o.Owners() {
		if !owner.Released {
			return false
		}
	}
	return true
}

// WorkspaceMatches checks the durable reservation against the current row.
func (o TrackerIntakeOwnership) WorkspaceMatches() bool {
	r := o.Recovery
	if o.Session == nil {
		return r.WorkspacePath == "" && r.WorkspaceRepoPath == "" && r.Branch == "" && !r.WorkspaceCreationIntent
	}
	s := o.Session
	if r.CleanupConfirmed {
		return s.ID == o.SessionID && s.ProjectID == o.ProjectID && s.IssueID == o.IssueID
	}
	if s.ID == o.SessionID && s.ProjectID == o.ProjectID && s.IssueID == o.IssueID && s.Metadata.WorkspacePath == "" && s.Metadata.WorkspaceRepoPath == "" && s.Metadata.Branch == "" && r.WorkspacePath != "" {
		if r.CapacityReleased {
			return true
		}
		for _, owner := range o.Owners() {
			if o.IsCurrent(owner) {
				return true
			}
		}
	}
	return s.ID == o.SessionID && s.ProjectID == o.ProjectID && s.IssueID == o.IssueID &&
		(r.WorkspacePath == "" || strings.TrimSpace(r.WorkspacePath) == strings.TrimSpace(s.Metadata.WorkspacePath)) &&
		(r.WorkspaceRepoPath == "" || strings.TrimSpace(r.WorkspaceRepoPath) == strings.TrimSpace(s.Metadata.WorkspaceRepoPath)) &&
		(r.Branch == "" || strings.TrimSpace(r.Branch) == strings.TrimSpace(s.Metadata.Branch)) &&
		(!r.WorkspaceCreationIntent || strings.TrimSpace(s.Metadata.WorkspacePath) != "")
}

// IsCurrent identifies owners that can receive a targeted operation.
func (o TrackerIntakeOwnership) IsCurrent(owner TrackerIntakeOwner) bool {
	if o.Session == nil || owner.Unknown {
		return false
	}
	s := o.Session
	if s.ID != o.SessionID || s.ProjectID != o.ProjectID || s.IssueID != o.IssueID {
		return false
	}
	if owner.Controller != "" {
		return NormalizeSessionMode(s.Mode) == SessionModeChat && strings.TrimSpace(s.Metadata.ControllerGeneration) == owner.Controller
	}
	if NormalizeSessionMode(s.Mode) == SessionModeChat {
		return false
	}
	if strings.TrimSpace(s.Metadata.RuntimeLaunchID) == owner.LaunchID && strings.TrimSpace(s.Metadata.RuntimeHandleID) == owner.HandleID {
		return true
	}
	if !o.Pending && o.Recovery.Failed != "" {
		return false
	}
	runtimeReleased := (s.Metadata.RuntimeHandleID == "" && s.Metadata.RuntimeLaunchID == "") || o.Recovery.HasStoppedOwner(s.Metadata.RuntimeHandleID, s.Metadata.RuntimeLaunchID, "")
	controllerReleased := s.Metadata.ControllerGeneration == "" || o.Recovery.HasStoppedOwner("", "", s.Metadata.ControllerGeneration)
	return runtimeReleased && controllerReleased && owner.LaunchID == strings.TrimSpace(o.Recovery.RuntimeLaunchID) && trackerOwnerHandle(o.Recovery.RuntimeHandleIDs, owner.HandleID)

}

// TrackerIntakeCapacity applies the shared ownership rule to project admission.
func TrackerIntakeCapacity(sessions []SessionRecord, pending []TrackerIntakePendingClaim, handled []TrackerIntakeHandledRecord, project ProjectID) (map[IssueID]bool, int) {
	seen := make(map[IssueID]bool)
	active := make(map[SessionID]bool)
	for i := range sessions {
		s := &sessions[i]
		if s.ProjectID != project {
			continue
		}
		if s.IssueID != "" && (!s.IsTerminated || s.MovedTo != nil) {
			seen[s.IssueID] = true
		}
		if s.IssueID != "" && !s.IsTerminated {
			active[s.ID] = true
		}
	}
	for _, owner := range TrackerIntakeOwnerships(sessions, pending, handled, project) {
		seen[owner.IssueID] = true
		active[owner.SessionID] = owner.HoldsCapacity()
	}
	count := 0
	for _, held := range active {
		if held {
			count++
		}
	}
	return seen, count
}

func trackerOwnerHandle(handles []string, handle string) bool {
	for _, h := range handles {
		if strings.TrimSpace(h) != "" && strings.TrimSpace(h) == handle {
			return true
		}
	}
	return false
}

// TrackerIntakeOwnerships joins durable ticket claims to their session rows.
func TrackerIntakeOwnerships(sessions []SessionRecord, pending []TrackerIntakePendingClaim, handled []TrackerIntakeHandledRecord, project ProjectID) []TrackerIntakeOwnership {
	rows := make(map[SessionID]*SessionRecord, len(sessions))
	for i := range sessions {
		if sessions[i].ProjectID == project {
			rows[sessions[i].ID] = &sessions[i]
		}
	}
	owners := make([]TrackerIntakeOwnership, 0, len(pending)+len(handled))
	for _, claim := range pending {
		if claim.ProjectID == project {
			owners = append(owners, TrackerIntakeOwnership{ProjectID: project, IssueID: claim.IssueID, SessionID: claim.SessionID, Pending: true, Recovery: claim.Recovery, Session: rows[claim.SessionID]})
		}
	}
	for _, claim := range handled {
		if claim.ProjectID != project {
			continue
		}
		r := claim.Recovery
		if claim.CapacityReleased {
			r.CapacityReleased, r.ReleasedRuntimeLaunchID, r.ReleasedControllerGeneration = true, claim.ReleasedRuntimeLaunchID, claim.ReleasedControllerGeneration
		}
		issueID := claim.IssueID
		if claim.StoredIssueID != "" {
			issueID = claim.StoredIssueID
		}
		owners = append(owners, TrackerIntakeOwnership{ProjectID: project, IssueID: issueID, SessionID: claim.SessionID, Recovery: r, Session: rows[claim.SessionID]})
	}
	return owners
}

// WithOwnerProof derives capacity and retires the retry hint only after conclusive proof.
func (o TrackerIntakeOwnership) WithOwnerProof(proof TrackerIntakeRecoveryReservation) TrackerIntakeOwnership {
	o.Recovery = proof
	o.Recovery.CapacityReleased = !o.HoldsCapacity()
	if o.Recovery.CapacityReleased && (len(proof.CompletedOwners) > 0 || len(proof.StoppedAgents) > 0) {
		o.Recovery.StopProofPending = false
	}
	return o
}

// OwnerProofPatch preserves every fact outside the independently verified proof delta.
func (o TrackerIntakeOwnership) OwnerProofPatch(proof TrackerIntakeRecoveryReservation) map[string]any {
	next := o.WithOwnerProof(proof)
	proof = next.Recovery
	patch := map[string]any{"capacityReleased": proof.CapacityReleased}
	if proof.StopProofPending != o.Recovery.StopProofPending {
		if proof.StopProofPending {
			patch["stopProofPending"] = true
		} else {
			patch["stopProofPending"] = nil
		}
	}
	if proof.CleanupConfirmed != o.Recovery.CleanupConfirmed {
		patch["cleanupConfirmed"] = proof.CleanupConfirmed
	}
	if !reflect.DeepEqual(proof.CompletedOwners, o.Recovery.CompletedOwners) {
		patch["completedOwners"] = proof.CompletedOwners
	}
	if !reflect.DeepEqual(proof.StoppedAgents, o.Recovery.StoppedAgents) {
		patch["stoppedAgents"] = proof.StoppedAgents
	}
	if proof.ReleasedRuntimeLaunchID != o.Recovery.ReleasedRuntimeLaunchID {
		patch["releasedRuntimeLaunchId"] = proof.ReleasedRuntimeLaunchID
	}
	if !reflect.DeepEqual(proof.ReleasedRuntimeHandleIDs, o.Recovery.ReleasedRuntimeHandleIDs) {
		patch["releasedRuntimeHandleIds"] = proof.ReleasedRuntimeHandleIDs
	}
	if proof.ReleasedControllerGeneration != o.Recovery.ReleasedControllerGeneration {
		patch["releasedControllerGeneration"] = proof.ReleasedControllerGeneration
	}
	return patch
}
