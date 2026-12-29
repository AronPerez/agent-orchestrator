package domain

import (
	"fmt"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// ErrMovedReportsUnrouted refuses a claim while reports that just went to a new
// manager are not routed there yet.
var ErrMovedReportsUnrouted = errors.New("moved reports are not routed yet")

// Manager is the session this one reports to: the one a person chose, else the
// one that started it. It is empty when neither is set, or when the session was
// started from another computer, whose ids mean nothing here.
func (s SessionRecord) Manager() SessionID {
	if s.ManagerSessionID != "" {
		return s.ManagerSessionID
	}
	if s.ParentHostID != "" {
		return ""
	}
	return s.ParentSessionID
}

// ReportsFollowUser says that the user follows this worker's reports themselves,
// so that they wake nobody. It ends when the worker is given a manager.
func (s SessionRecord) ReportsFollowUser() bool {
	return s.StartedByUser && s.ManagerSessionID == ""
}

// ReportTarget is where reports of worker go when manager is its Manager: that
// session, or empty for the project's orchestrator. found is false when the
// manager does not exist.
func ReportTarget(worker, manager SessionRecord, found bool) SessionID {
	if !found || (manager.Kind == KindOrchestrator && worker.Kind != KindSubagent) {
		return ""
	}
	return manager.ID
}

// TakesReports says that reports can be given to this session now. When its
// workers' manager does not, they go to the project's orchestrator.
func (s SessionRecord) TakesReports() bool {
	return !s.IsTerminated && s.Activity.State != ActivityExited
}

// ReportReceiver is who gets a report filed for target, its ReportTarget, now:
// manager, the row of target, when it takes one, else the project's
// orchestrator. A subagent's result waits for the session that started it.
func ReportReceiver(target SessionID, manager SessionRecord, takes, fromSubagent bool, orchestrator func() (SessionRecord, bool, error)) (SessionRecord, bool, error) {
	switch {
	case target != "" && takes:
		return manager, true, nil
	case target != "" && fromSubagent:
		return SessionRecord{}, false, nil
	}
	return orchestrator()
}

// ReportDueAt is when a report filed at is due if nothing else decides it.
func ReportDueAt(state ReportState, at time.Time) time.Time {
	switch state {
	case ReportDone:
		return at.Add(ReportSettlementWindow)
	case ReportNeedsInput, ReportStuck, ReportBlocked:
		return at
	default:
		return at.Add(ReportBatchFallback)
	}
}

// ManagerChange asks for a session to report to Manager, or as it did when it
// was started when that is empty.
type ManagerChange struct {
	Worker, Manager SessionID
	At              time.Time
	// NoticeID names the notices of this change.
	NoticeID string
	// LedgerOrigin names this computer in the decision ledger. Without it no
	// question moves.
	LedgerOrigin string
}

// ManagerChanged is what a ManagerChange did.
type ManagerChanged struct {
	// Manager and Previous are the stored values, empty for "as started".
	Manager, Previous SessionID
	// MovedQuestions counts the waiting questions now in another stream.
	MovedQuestions int
}

// ManagerRefusal is why a session cannot get a manager.
type ManagerRefusal string

// Reasons to refuse a ManagerChange.
const (
	ManagerRefusedUnknownSession ManagerRefusal = "unknown session"
	ManagerRefusedNotWorker      ManagerRefusal = "not a worker"
	ManagerRefusedWorkerClosed   ManagerRefusal = "worker closed"
	ManagerRefusedUnknown        ManagerRefusal = "unknown manager"
	ManagerRefusedClosed         ManagerRefusal = "manager closed"
	ManagerRefusedMoved          ManagerRefusal = "manager moved to another computer"
	ManagerRefusedElsewhere      ManagerRefusal = "manager on another computer"
	ManagerRefusedHidden         ManagerRefusal = "manager hidden"
	ManagerRefusedOtherProject   ManagerRefusal = "manager in another project"
	ManagerRefusedSelf           ManagerRefusal = "manager is the session itself"
	ManagerRefusedLoop           ManagerRefusal = "loop"
)

// ManagerChangeRefusedError is a refused ManagerChange.
type ManagerChangeRefusedError struct {
	Reason ManagerRefusal
	// Session is the one the reason is about.
	Session SessionID
}

func (e *ManagerChangeRefusedError) Error() string {
	return fmt.Sprintf("change manager: %s: %s", e.Reason, e.Session)
}

// ManagedWorkerRefusal is why session cannot be given a manager, or empty.
func ManagedWorkerRefusal(session SessionRecord) ManagerRefusal {
	switch {
	case session.IsTaskPreparation:
		return ManagerRefusedUnknownSession
	case session.Kind != KindWorker, session.RequestedOutput == RequestedOutputRoutine:
		return ManagerRefusedNotWorker
	case session.IsTerminated:
		return ManagerRefusedWorkerClosed
	}
	return ""
}

// ManagerRefusalFor is why manager cannot be the manager of worker, or empty.
// moved says that manager went to another computer. Loops are checked apart.
func ManagerRefusalFor(worker, manager SessionRecord, moved bool) ManagerRefusal {
	switch {
	case manager.ID == worker.ID:
		return ManagerRefusedSelf
	case manager.IsTaskPreparation, manager.Kind == KindSubagent, manager.RequestedOutput == RequestedOutputRoutine:
		return ManagerRefusedHidden
	case manager.ProjectID != worker.ProjectID:
		return ManagerRefusedOtherProject
	case moved, manager.MovedTo != nil:
		return ManagerRefusedMoved
	case manager.IsTerminated:
		return ManagerRefusedClosed
	}
	return ""
}

// ManagerChangeNotice is a message that tells Receiver of a manager change.
type ManagerChangeNotice struct {
	ID       string
	Worker   SessionID
	Receiver SessionID
	Message  string
	// Sending is set from just before the send, so a notice that still has it
	// after a restart may have arrived.
	Sending   bool
	CreatedAt time.Time
}

// What the worker and its new manager read. NAME (ID) goes in for %s.
const (
	managerChangedForWorker  = "Your manager changed. From now on you report to %s. Your task stays the same."
	managerChangedForManager = "%s now reports to you."
)

// ManagerChangeNotices are the messages of a change that made worker report to
// manager. With no manager, only the worker is told, and orchestrator is who
// gets its reports then; with neither, nobody is.
func ManagerChangeNotices(change ManagerChange, worker SessionRecord, manager, orchestrator *SessionRecord) []ManagerChangeNotice {
	receiver := manager
	if receiver == nil {
		receiver = orchestrator
	}
	if receiver == nil {
		return nil
	}
	notices := []ManagerChangeNotice{{
		ID: change.NoticeID + ":worker", Worker: worker.ID, Receiver: worker.ID, CreatedAt: change.At,
		Message: fmt.Sprintf(managerChangedForWorker, nameAndID(*receiver)),
	}}
	if manager != nil {
		notices = append(notices, ManagerChangeNotice{
			ID: change.NoticeID + ":manager", Worker: worker.ID, Receiver: manager.ID, CreatedAt: change.At,
			Message: fmt.Sprintf(managerChangedForManager, nameAndID(worker)),
		})
	}
	return notices
}

func nameAndID(session SessionRecord) string {
	name := session.DisplayName
	if session.Kind == KindOrchestrator {
		name = "Orchestrator"
	}
	if name == "" {
		return string(session.ID)
	}
	return fmt.Sprintf("%s (%s)", name, session.ID)
}
