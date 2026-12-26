package notification

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// The phone app in the App Store predates decision calls. It has no
// decision_needed case, so a tap on one (in its feed or on a push) falls
// through to its Pull Requests list. It also merges the feeds of every machine
// it is paired with, and every linked machine holds a synced copy of each call,
// so it would list one call once per machine.
//
// Its view is therefore narrower than the desktop's: a decision row is listed
// only by the machine that raised the call, and in the needs_input shape the
// app already handles, naming the session that asked, so a tap opens that
// session. A swarm's ending is newer than the app too, and is sent as an
// orchestrator message. The stored record, the desktop, the CLI, and every
// other kind are unchanged.

// DecisionOwnerLookup names the local session a phone opens for a decision
// call. It returns "" (and no error) when there is no such session.
type DecisionOwnerLookup interface {
	DecisionOwnerSession(ctx context.Context, callID string) (domain.SessionID, error)
}

type phoneScope struct {
	hostID string
	owners DecisionOwnerLookup
}

// SetPhoneScope sets this machine's host id and the owner lookup used for the
// phone's view. The host identity is resolved after the Manager is built, so
// this is set later, before the API serves; it is safe to call concurrently.
func (m *Manager) SetPhoneScope(hostID string, owners DecisionOwnerLookup) {
	m.phone.Store(&phoneScope{hostID: hostID, owners: owners})
}

// listScope returns the scope to list with: the zero scope (every row) for
// the desktop and the CLI, or for a phone before the host identity is known.
func (m *Manager) listScope(phone bool) phoneScope {
	if !phone {
		return phoneScope{}
	}
	if scope := m.phone.Load(); scope != nil {
		return *scope
	}
	return phoneScope{}
}

// forPhone rewrites a decision notification into the needs_input shape, and a
// swarm's ending into an orchestrator message. Every other kind is returned as
// it is. A call with no session to open gets an empty session, which the app
// reports as not available rather than routing to Pull Requests. A swarm whose
// goal's session is gone has none either, and there the app does open them.
func (m *Manager) forPhone(ctx context.Context, scope phoneScope, n Notification) Notification {
	// The app would label an unknown type with its raw word.
	if n.Type.TargetsSwarm() {
		n.Type = domain.NotificationOrchestratorMessage
		n.Target = Target{Kind: TargetSession, SessionID: n.SessionID}
		return n
	}
	if !n.Type.TargetsDecision() {
		return n
	}
	var owner domain.SessionID
	if scope.owners != nil {
		found, err := scope.owners.DecisionOwnerSession(ctx, n.DecisionCallID)
		if err != nil {
			// Ids only: call text never reaches logs.
			m.logger.WarnContext(ctx, "decision owner lookup failed", "call", n.DecisionCallID, "error", err)
		} else {
			owner = found
		}
	}
	n.Type = domain.NotificationNeedsInput
	n.SessionID = owner
	n.Target = Target{Kind: TargetSession, SessionID: owner}
	return n
}

// DecisionCallReader reads one decision call's read model.
type DecisionCallReader interface {
	GetDecisionCall(ctx context.Context, callID string) (domain.DecisionCall, bool, error)
}

// SessionReader reports whether a session exists on this machine.
type SessionReader interface {
	GetSession(ctx context.Context, id domain.SessionID) (domain.SessionRecord, bool, error)
}

// StoreDecisionOwners resolves a call's owner session from the ledger and
// session stores. Only a call raised on this machine (HostID) names a session
// here: session ids are per machine, so another machine's owner id could name
// an unrelated local session. An owner that no longer exists resolves to "".
type StoreDecisionOwners struct {
	HostID   string
	Calls    DecisionCallReader
	Sessions SessionReader
}

// DecisionOwnerSession implements DecisionOwnerLookup.
func (o StoreDecisionOwners) DecisionOwnerSession(ctx context.Context, callID string) (domain.SessionID, error) {
	call, ok, err := o.Calls.GetDecisionCall(ctx, callID)
	if err != nil {
		return "", err
	}
	if !ok || o.HostID == "" || call.Origin != o.HostID || call.Raised.OwnerSessionID == "" {
		return "", nil
	}
	owner := call.Raised.OwnerSessionID
	if _, ok, err := o.Sessions.GetSession(ctx, owner); err != nil || !ok {
		return "", err
	}
	return owner, nil
}
