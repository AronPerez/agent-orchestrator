package decision

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/workspacesnapshot"
)

// ErrSessionEnded marks a session that can no longer take a message.
var ErrSessionEnded = errors.New("decision: session can no longer take a message")

// ErrSessionBusy marks a session that cannot take a message during its current operation.
var ErrSessionBusy = errors.New("decision: a session operation is in progress")

const operationLimit = sessionmanager.BackgroundStartLimit

// Messenger delivers a decision as the person's own turn.
type Messenger interface {
	// DeliverAsPerson returns an error wrapping ErrSessionEnded when the session
	// can no longer take a message, and ErrSessionBusy while an operation holds it.
	DeliverAsPerson(context.Context, domain.SessionID, string, string, time.Time) error
}

// FallbackOutcomeAuthorizer lets a selected fallback session record an outcome
// while its accepted delivery is still waiting to become durable in the ledger.
type FallbackOutcomeAuthorizer interface {
	AuthorizeFallbackOutcome(string, string, domain.SessionID) bool
	RevokeFallbackOutcome(string, string, domain.SessionID)
}

// DeliveryStore is the durable decision-delivery boundary.
type DeliveryStore interface {
	ListDecisionEntries(context.Context, string) ([]domain.DecisionEntry, error)
	ListSessionWorktrees(context.Context, domain.SessionID) ([]domain.SessionWorktreeRecord, error)
	GetSession(context.Context, domain.SessionID) (domain.SessionRecord, bool, error)
	ListSessions(context.Context, domain.ProjectID) ([]domain.SessionRecord, error)
	SetSessionPlanFirstState(context.Context, domain.SessionID, domain.PlanFirstState) (bool, error)
	AppendDecisionEntry(context.Context, domain.DecisionEntry, time.Time) (domain.DecisionEntry, domain.DecisionCall, error)
	GetDecisionCall(context.Context, string) (domain.DecisionCall, bool, error)
	ListDecisionCallsForSession(context.Context, string, domain.SessionID, int) ([]domain.DecisionCall, error)
	ListDecisionCallsAwaitingDelivery(context.Context, string) ([]domain.DecisionCall, error)
	ProjectConversation(context.Context, domain.ProjectID) (domain.ConversationRecord, error)
	ConversationMessageByClientID(context.Context, string, string) (domain.ConversationMessage, bool, error)
	TurnByID(context.Context, string) (domain.ConversationTurn, error)
	RetryTurnIDForSource(context.Context, string, string) (string, bool, error)
	ListDecisionCallsByOriginTurn(context.Context, []string) ([]domain.DecisionCall, error)
}

// DelivererDeps configures decision answer delivery.
type DelivererDeps struct {
	Store          DeliveryStore
	Messenger      Messenger
	HostID         string
	MutationGate   *MutationGate
	Now            func() time.Time
	NewID          func(prefix string) string
	RetryDelay     time.Duration
	AttemptTimeout time.Duration
	Log            *slog.Logger
	// FallbackAuthorizer is shared with the decision service in daemon wiring.
	FallbackAuthorizer FallbackOutcomeAuthorizer
	// WatchOrchestratorStart returns a check that reports whether a start or
	// replacement of the project's orchestrator ran since the call. It must not block.
	WatchOrchestratorStart func(domain.ProjectID) func() bool
	// Arrived is told which session has the person's answer or dismissal, and since when. Optional.
	Arrived func(context.Context, domain.SessionID, time.Time)
}

// Deliverer sends pending standing answers and records their delivery state.
type Deliverer struct {
	workspaceSnapshot func(context.Context, string, []domain.SessionWorktreeRecord) (string, error)

	store          DeliveryStore
	messenger      Messenger
	hostID         string
	now            func() time.Time
	newID          func(string) string
	retryDelay     time.Duration
	attemptTimeout time.Duration
	log            *slog.Logger
	fallback       FallbackOutcomeAuthorizer
	watchStart     func(domain.ProjectID) func() bool
	arrived        func(context.Context, domain.SessionID, time.Time)
	mutationGate   *MutationGate
	wake           chan struct{}
	mu             sync.Mutex
	waits          map[string]*answerWait
}

type answerWait struct {
	// busySince is the first of an unbroken run of busy refusals. Operations that
	// follow each other between two passes count as one wait.
	busySince   time.Time
	limitLogged bool
	heldLogged  bool
	// orchestratorLogged is heldLogged for a wait on the project orchestrator.
	orchestratorLogged bool
}

// NewDeliverer constructs an idle decision answer deliverer.
func NewDeliverer(d DelivererDeps) *Deliverer {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.NewID == nil {
		d.NewID = func(prefix string) string { return prefix + uuid.NewString() }
	}
	if d.RetryDelay <= 0 {
		d.RetryDelay = 30 * time.Second
	}
	if d.AttemptTimeout <= 0 {
		d.AttemptTimeout = 30 * time.Second
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.MutationGate == nil {
		d.MutationGate = &MutationGate{}
	}
	if d.WatchOrchestratorStart == nil {
		d.WatchOrchestratorStart = func(domain.ProjectID) func() bool { return func() bool { return false } }
	}
	return &Deliverer{
		workspaceSnapshot: workspacesnapshot.Capture,
		store:             d.Store, messenger: d.Messenger, hostID: d.HostID,
		now: d.Now, newID: d.NewID, retryDelay: d.RetryDelay, attemptTimeout: d.AttemptTimeout, log: d.Log,
		fallback: d.FallbackAuthorizer, mutationGate: d.MutationGate, wake: make(chan struct{}, 1),
		watchStart: d.WatchOrchestratorStart, arrived: d.Arrived,
		waits: make(map[string]*answerWait),
	}
}

// Wake asks the deliverer to inspect durable pending calls.
func (d *Deliverer) Wake() {
	if d == nil {
		return
	}
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Start runs delivery until ctx is cancelled and returns its completion signal.
func (d *Deliverer) Start(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		d.run(ctx)
	}()
	return done
}

func (d *Deliverer) run(ctx context.Context) {
	for {
		pending, err := d.RunDue(ctx)
		if err != nil {
			d.log.Warn("decision delivery pass failed", "err", err)
			pending = 1
		}
		if pending == 0 {
			select {
			case <-ctx.Done():
				return
			case <-d.wake:
			}
			continue
		}
		timer := time.NewTimer(d.retryDelay)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return
		case <-d.wake:
			if !timer.Stop() {
				<-timer.C
			}
		case <-timer.C:
		}
	}
}

// RunDue tries every pending delivery once and returns how many are still pending.
func (d *Deliverer) RunDue(ctx context.Context) (int, error) {
	if d == nil || d.store == nil || d.messenger == nil {
		return 0, errors.New("decision deliverer dependencies are required")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	calls, err := d.store.ListDecisionCallsAwaitingDelivery(ctx, d.hostID)
	if err != nil {
		return 0, err
	}
	d.forgetSettled(calls)
	pending := 0
	blocked := make(map[string]bool)
	sentAnswers := make(map[string]bool)
	for _, call := range calls {
		if blocked[call.ID] {
			pending++
			continue
		}
		if call.StandingKind == domain.DecisionKindAnswered && sentAnswers[call.ID] {
			call.Redelivery = true
		}
		retry, sent := d.deliverCurrent(ctx, call)
		if sent && call.StandingKind == domain.DecisionKindAnswered {
			sentAnswers[call.ID] = true
		}
		if retry {
			pending++
			blocked[call.ID] = true
		}
	}
	return pending, nil
}

func (d *Deliverer) deliverCurrent(ctx context.Context, call domain.DecisionCall) (bool, bool) {
	gateHeld := isPlanFirstCall(call) || call.Raised.Result != nil
	if gateHeld {
		unlock, err := d.mutationGate.acquire(ctx, decisionMutationKey(call))
		if err != nil {
			d.logFailure(call.ID, "lock current plan answer", err)
			return true, false
		}
		defer unlock()
	}

	current, found, err := d.store.GetDecisionCall(ctx, call.ID)
	if err != nil || !found {
		if err == nil {
			err = errors.New("current decision call no longer exists")
		}
		d.logFailure(call.ID, "load current answer", err)
		return true, false
	}
	if isPlanFirstCall(call) {
		authoritative, found, err := newestPlanFirstCall(ctx, d.store, current.Origin, current.Raised.OwnerSessionID)
		if err != nil {
			d.logFailure(call.ID, "load current plan call", err)
			return true, false
		}
		if !found {
			d.logFailure(call.ID, "load current plan call", errors.New("owner has no plan-first call"))
			return true, false
		}
		if authoritative.ID != current.ID || authoritative.StandingEntryID != current.StandingEntryID {
			return !d.record(ctx, call, domain.DecisionDeliveredPayload{
				ForEntry: call.StandingEntryID, Status: domain.DecisionDeliveredSuperseded,
			}), false
		}
		if current.Delivery == domain.DecisionDeliveryPending && !d.holdPlanFirstBeforeDelivery(ctx, current) {
			return true, false
		}
	}
	if current.StandingEntryID != call.StandingEntryID {
		return !d.record(ctx, call, domain.DecisionDeliveredPayload{
			ForEntry: call.StandingEntryID, Status: domain.DecisionDeliveredSuperseded,
		}), false
	}
	if current.Origin != d.hostID || (current.StandingEntryID == call.StandingEntryID && current.Delivery != domain.DecisionDeliveryPending) {
		return false, false
	}
	if send, retry := d.answerDelivery(ctx, current, gateHeld); !send {
		return retry, false
	}
	current.Redelivery = current.Redelivery || call.Redelivery
	attemptCtx, cancel := context.WithTimeout(ctx, d.attemptTimeout)
	defer cancel()
	if current.Raised.Result != nil && current.StandingKind == domain.DecisionKindAnswered && current.Choice == domain.DecisionChoiceOption && current.Option == 1 {
		entries, err := d.store.ListDecisionEntries(attemptCtx, current.ID)
		if err != nil {
			d.logFailure(current.ID, "load standing answer", err)
			return true, false
		}
		var answer domain.DecisionAnsweredPayload
		found := false
		for _, entry := range entries {
			if entry.ID == current.StandingEntryID {
				found = json.Unmarshal(entry.Payload, &answer) == nil
				break
			}
		}
		if !found {
			d.logFailure(current.ID, "load standing answer", errors.New("answer unavailable"))
			return true, false
		}
		var revision string
		if answer.SeenResultRevision != "" {
			revision, err = captureResultRevision(attemptCtx, d.store, d.workspaceSnapshot, current.Raised.Result.SessionID)
		}
		outdated, err := resultRevisionOutdated(answer.SeenResultRevision, current.Raised.Result.WorkspaceRevision, revision, err)
		if err != nil {
			d.logFailure(current.ID, "read result revision", err)
			return true, false
		}
		if outdated {
			return !d.record(attemptCtx, current, domain.DecisionDeliveredPayload{ForEntry: current.StandingEntryID, Status: domain.DecisionDeliveredOutdated}), false
		}
	}
	return d.deliver(attemptCtx, current, gateHeld)
}

func (d *Deliverer) answerDelivery(ctx context.Context, call domain.DecisionCall, gateHeld bool) (bool, bool) {
	if isPlanFirstCall(call) || (call.StandingKind != domain.DecisionKindAnswered && call.StandingKind != domain.DecisionKindOverruled) {
		return true, false
	}
	if !gateHeld {
		unlock, err := d.mutationGate.acquire(ctx, decisionMutationKey(call))
		if err != nil {
			d.logFailure(call.ID, "lock answer outcome", err)
			return false, true
		}
		defer unlock()
	}
	entries, err := d.store.ListDecisionEntries(ctx, call.ID)
	if err != nil {
		d.logFailure(call.ID, "load answer outcome", err)
		return false, true
	}
	snapshot, closed, ok := domain.ReduceDecisionCallForDelivery(entries)
	if !ok || snapshot.StandingEntryID != call.StandingEntryID {
		return false, true
	}
	return snapshot.Origin == d.hostID && snapshot.Delivery == domain.DecisionDeliveryPending && !snapshot.Retired && !closed, false
}

func (d *Deliverer) lockAnswerSend(ctx context.Context, call domain.DecisionCall, gateHeld bool) (func(), bool, bool) {
	unlock := func() {}
	if !gateHeld && !isPlanFirstCall(call) && (call.StandingKind == domain.DecisionKindAnswered || call.StandingKind == domain.DecisionKindOverruled) {
		var err error
		unlock, err = d.mutationGate.acquire(ctx, decisionMutationKey(call))
		if err != nil {
			d.logFailure(call.ID, "lock answer delivery", err)
			return nil, false, true
		}
	}
	if send, retry := d.answerDelivery(ctx, call, true); !send {
		unlock()
		return nil, false, retry
	}
	return unlock, true, false
}

func (d *Deliverer) holdPlanFirstBeforeDelivery(ctx context.Context, call domain.DecisionCall) bool {
	owner, found, err := d.store.GetSession(ctx, call.Raised.OwnerSessionID)
	if err != nil {
		d.logFailure(call.ID, "load plan-first owner", err)
		return false
	}
	if !found || !owner.PlanFirstState.Enabled() {
		return true
	}
	next := domain.PlanFirstPending
	if call.StandingKind != domain.DecisionKindAnswered || call.Choice != domain.DecisionChoiceOption || call.Option == 3 {
		next = domain.PlanFirstDeclined
	}
	updated, err := d.store.SetSessionPlanFirstState(ctx, owner.ID, next)
	if err != nil {
		d.logFailure(call.ID, "hold plan-first gate", err)
		return false
	}
	if !updated {
		d.logFailure(call.ID, "hold plan-first gate", errors.New("owner session no longer exists"))
		return false
	}
	return true
}

// deliver reports whether the entry needs another attempt and whether its
// message reached a session during this attempt.
func (d *Deliverer) deliver(ctx context.Context, call domain.DecisionCall, gateHeld bool) (bool, bool) {
	owner, found, err := d.store.GetSession(ctx, call.Raised.OwnerSessionID)
	if err != nil {
		d.logFailure(call.ID, "load owner", err)
		return true, false
	}
	ownerCanReturn := found && !owner.IsTerminated
	ended, handover := !ownerCanReturn, OwnerEnded
	if ended {
		// If the owner comes back, only a new full limit makes it busy.
		if wait := d.waits[call.StandingEntryID]; wait != nil {
			wait.busySince, wait.limitLogged, wait.heldLogged = time.Time{}, false, false
		}
	} else {
		unlock, send, retry := d.lockAnswerSend(ctx, call, gateHeld)
		if !send {
			return retry, false
		}
		// An answer the orchestrator may already have is not sent here as well.
		held, err := d.readOrchestratorCopy(ctx, owner, call)
		if err != nil {
			unlock()
			d.logFailure(call.ID, "read the orchestrator's copy", err)
			return true, false
		}
		if held.session != "" {
			defer unlock()
			return d.settleOrchestratorCopy(ctx, call, held)
		}
		text, other := DeliveryMessage(call, NoHandover), ""
		staffing := isStaffingAnswer(call)
		if staffing {
			stopped, err := d.goalStopped(ctx, owner.ProjectID, call)
			if err != nil {
				unlock()
				d.logFailure(call.ID, "read the goal's turns", err)
				return true, false
			}
			other = answerMessage(call, NoHandover, staleGoalStopped)
			if stopped {
				text, other = other, text
			}
		}
		sendOwner := func(text string) error {
			return d.messenger.DeliverAsPerson(ctx, owner.ID, text, call.StandingEntryID, d.now().UTC())
		}
		err = sendOwner(text)
		// An earlier unconfirmed attempt used the other words.
		if other != "" && errors.Is(err, domain.ErrClientMessageConflict) {
			err = sendOwner(other)
		}
		dismissed := call.StandingKind == domain.DecisionKindDismissed
		// Only the owner needs a dismissal, and a team starts only for the
		// orchestrator that asked: both wait without a limit until the owner can
		// take it or is terminated.
		ownerOnly := dismissed || staffing
		outlasted := !ownerOnly && d.operationOutlasted(call, err)
		switch {
		case err == nil:
			if !d.applyPlanFirstAnswer(ctx, owner, call) {
				unlock()
				return true, true
			}
			recorded := d.record(ctx, call, domain.DecisionDeliveredPayload{
				ForEntry: call.StandingEntryID, Status: domain.DecisionDeliveredSent,
				SessionID: owner.ID, SessionName: sessionName(owner),
			})
			unlock()
			return !recorded, true
		case ownerOnly && (errors.Is(err, ErrSessionEnded) || errors.Is(err, ErrSessionBusy)):
			unlock()
			d.logHeld(call, err)
			return true, false
		case errors.Is(err, ErrSessionEnded), outlasted:
			unlock()
			// A stopped plan-first worker is resumable. Keep the answer pending
			// instead of delivering it elsewhere (or recording no_session), so
			// the worker receives the approval after it resumes.
			if owner.PlanFirstState.Enabled() && isPlanFirstCall(call) {
				d.logWaiting(call)
				return true, false
			}
			ended = true
			if outlasted {
				handover = OwnerBusy
			}
		default:
			unlock()
			d.logFailure(call.ID, "send to owner", err)
			return true, false
		}
	}
	if !ended {
		return true, false
	}
	return d.deliverFallback(ctx, call, ownerCanReturn, handover, gateHeld)
}

func (d *Deliverer) applyPlanFirstAnswer(ctx context.Context, owner domain.SessionRecord, call domain.DecisionCall) bool {
	if !owner.PlanFirstState.Enabled() || !isPlanFirstCall(call) {
		return true
	}
	next := domain.PlanFirstDeclined
	if call.StandingKind == domain.DecisionKindAnswered && call.Choice == domain.DecisionChoiceOption &&
		(call.Option == 1 || (call.Option == 2 && strings.TrimSpace(call.Note) != "")) {
		next = domain.PlanFirstApproved
	} else if call.StandingKind == domain.DecisionKindAnswered && call.Choice == domain.DecisionChoiceOption && call.Option == 2 {
		next = domain.PlanFirstPending
	}
	updated, err := d.store.SetSessionPlanFirstState(ctx, owner.ID, next)
	if err != nil {
		d.logFailure(call.ID, "update plan-first gate", err)
		return false
	}
	if !updated {
		d.logFailure(call.ID, "update plan-first gate", errors.New("owner session no longer exists"))
		return false
	}
	return true
}

func isPlanFirstCall(call domain.DecisionCall) bool {
	if call.Raised.Reference != domain.PlanFirstDecisionReference || call.Raised.Title != "Approve this plan?" || len(call.Raised.Options) != 3 {
		return false
	}
	return call.Raised.Options[0].Label == "Approve" &&
		call.Raised.Options[1].Label == "Approve with changes" &&
		call.Raised.Options[2].Label == "Do not proceed"
}

// deliverFallback sends the answer to the project's orchestrator instead.
// ownerCanReturn says the owner has stopped but is not terminated, so it may
// take the answer itself later.
func (d *Deliverer) deliverFallback(ctx context.Context, call domain.DecisionCall, ownerCanReturn bool, handover Handover, gateHeld bool) (bool, bool) {
	if send, retry := d.answerDelivery(ctx, call, gateHeld); !send {
		return retry, false
	}
	var orchestrator domain.SessionRecord
	found := false
	if call.Raised.ProjectID != "" {
		sessions, err := d.store.ListSessions(ctx, call.Raised.ProjectID)
		if err != nil {
			d.logFailure(call.ID, "list fallback sessions", err)
			return true, false
		}
		orchestrator, found = domain.ActiveOrchestrator(sessions)
		if found && orchestrator.ID == call.Raised.OwnerSessionID {
			found = false
		}
	}
	if !found {
		return d.noRecipient(ctx, call, ownerCanReturn, gateHeld), false
	}
	newGrant := false
	if d.fallback != nil {
		newGrant = d.fallback.AuthorizeFallbackOutcome(call.ID, call.StandingEntryID, orchestrator.ID)
	}
	revoke := func() {
		if d.fallback != nil {
			d.fallback.RevokeFallbackOutcome(call.ID, call.StandingEntryID, orchestrator.ID)
		}
	}
	revokeAttempt := func() {
		if newGrant {
			revoke()
		}
	}
	send := func(text string) error {
		return d.messenger.DeliverAsPerson(ctx, orchestrator.ID, text, call.StandingEntryID, d.now().UTC())
	}
	unlock, eligible, retry := d.lockAnswerSend(ctx, call, gateHeld)
	if !eligible {
		revokeAttempt()
		return retry, false
	}
	first, earlier := fallbackTexts(call, handover)
	err := send(first)
	for _, text := range earlier {
		if !errors.Is(err, domain.ErrClientMessageConflict) {
			break
		}
		unlock()
		// An earlier unconfirmed attempt used other words. The orchestrator's
		// chat finds that message only by the same words.
		unlock, eligible, retry = d.lockAnswerSend(ctx, call, gateHeld)
		if !eligible {
			revokeAttempt()
			return retry, false
		}
		err = send(text)
	}
	switch {
	case err == nil:
		recorded := d.record(ctx, call, domain.DecisionDeliveredPayload{
			ForEntry: call.StandingEntryID, Status: domain.DecisionDeliveredSent,
			SessionID: orchestrator.ID, SessionName: sessionName(orchestrator), Fallback: true,
		})
		if recorded {
			revoke()
		}
		unlock()
		return !recorded, true
	case errors.Is(err, ports.ErrDeliveryUnconfirmed):
		unlock()
		// The message reached the agent surface, so the fallback may already be
		// acting on it even though AO missed the acceptance signal. Retain its
		// answer-scoped authority while the delivery remains pending for retry.
		d.logFailure(call.ID, "confirm fallback orchestrator delivery", err)
		return true, false
	case errors.Is(err, ErrSessionEnded):
		unlock()
		revokeAttempt()
		return d.noRecipient(ctx, call, ownerCanReturn, gateHeld), false
	default:
		unlock()
		revokeAttempt()
		d.logFailure(call.ID, "send to fallback orchestrator", err)
		return true, false
	}
}

// noRecipient reports whether an answer nobody can take now needs another
// attempt. Recording no_session ends delivery for good, so it is only for when
// neither the owner nor a project orchestrator can come back or is being started.
func (d *Deliverer) noRecipient(ctx context.Context, call domain.DecisionCall, ownerCanReturn, gateHeld bool) bool {
	unlock, eligible, retry := d.lockAnswerSend(ctx, call, gateHeld)
	if !eligible {
		return retry
	}
	defer unlock()
	if ownerCanReturn {
		d.logWaiting(call)
		return true
	}
	// A restart or an account move leaves the orchestrator exited for a moment,
	// not terminated. Read the sessions here: it may have changed since it was picked.
	if call.Raised.ProjectID != "" {
		// Watch before the read: a replacement ends the old orchestrator before the new one exists.
		started := d.watchStart(call.Raised.ProjectID)
		sessions, err := d.store.ListSessions(ctx, call.Raised.ProjectID)
		if err != nil {
			d.logFailure(call.ID, "list fallback sessions", err)
			return true
		}
		if i := slices.IndexFunc(sessions, func(s domain.SessionRecord) bool {
			return s.Kind == domain.KindOrchestrator && !s.IsTerminated
		}); i >= 0 {
			d.logWaitingForOrchestrator(call, sessions[i].ID)
			return true
		}
		if started() {
			return true
		}
	}
	return !d.record(ctx, call, domain.DecisionDeliveredPayload{
		ForEntry: call.StandingEntryID, Status: domain.DecisionDeliveredNoSession,
	})
}

func (d *Deliverer) record(ctx context.Context, call domain.DecisionCall, payload domain.DecisionDeliveredPayload) bool {
	raw, err := json.Marshal(payload)
	if err != nil {
		d.logFailure(call.ID, "encode delivery", err)
		return false
	}
	now := d.now().UTC()
	_, _, err = d.store.AppendDecisionEntry(ctx, domain.DecisionEntry{
		ID: d.newID("dent_"), Origin: d.hostID, CallID: call.ID,
		Kind: domain.DecisionKindDelivered, Payload: raw, WrittenAt: now,
		AuthorKind: domain.DecisionAuthorSystem,
	}, now)
	if err != nil {
		d.logFailure(call.ID, "record delivery", err)
		return false
	}
	d.sayArrived(ctx, call, payload)
	return true
}

func (d *Deliverer) operationOutlasted(call domain.DecisionCall, err error) bool {
	wait := d.waitFor(call)
	if !errors.Is(err, ErrSessionBusy) {
		wait.busySince, wait.limitLogged = time.Time{}, false
		return false
	}
	now := d.now()
	if wait.busySince.IsZero() {
		wait.busySince = now
	}
	if now.Sub(wait.busySince) < operationLimit {
		return false
	}
	if !wait.limitLogged {
		wait.limitLogged = true
		d.log.Warn("decision answer no longer waits for a session operation",
			"call", call.ID, "session", call.Raised.OwnerSessionID, "limit", operationLimit, "err", err)
	}
	return true
}

func (d *Deliverer) logWaiting(call domain.DecisionCall) {
	wait := d.waitFor(call)
	if wait.heldLogged || wait.limitLogged {
		return
	}
	wait.heldLogged = true
	d.log.Warn("decision answer waits for its stopped session", "call", call.ID, "session", call.Raised.OwnerSessionID)
}

// logWaitingForOrchestrator logs once per entry that an answer whose asking
// session is gone waits for the project orchestrator.
func (d *Deliverer) logWaitingForOrchestrator(call domain.DecisionCall, orchestrator domain.SessionID) {
	wait := d.waitFor(call)
	if wait.orchestratorLogged {
		return
	}
	wait.orchestratorLogged = true
	d.log.Warn("decision answer waits for the stopped project orchestrator", "call", call.ID, "session", orchestrator)
}

// logHeld logs once per entry that only its owner can take, whether that owner
// is busy, stopped or moves between the two.
func (d *Deliverer) logHeld(call domain.DecisionCall, err error) {
	if !errors.Is(err, ErrSessionBusy) {
		d.logWaiting(call)
		return
	}
	if wait := d.waitFor(call); !wait.heldLogged {
		wait.heldLogged = true
		d.logFailure(call.ID, "send to owner", err)
	}
}

func (d *Deliverer) waitFor(call domain.DecisionCall) *answerWait {
	wait, ok := d.waits[call.StandingEntryID]
	if !ok {
		wait = &answerWait{}
		d.waits[call.StandingEntryID] = wait
	}
	return wait
}

func (d *Deliverer) forgetSettled(pending []domain.DecisionCall) {
	maps.DeleteFunc(d.waits, func(entry string, _ *answerWait) bool {
		return !slices.ContainsFunc(pending, func(call domain.DecisionCall) bool { return call.StandingEntryID == entry })
	})
}

func (d *Deliverer) logFailure(callID, operation string, err error) {
	d.log.Warn("decision delivery remains pending", "call", callID, "operation", operation, "err", err)
}
