// Package decision owns the decision ledger's actor and state rules.
package decision

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/workspacesnapshot"
)

// Store is the persistence boundary used by the decision service.
type Store interface {
	GetReport(context.Context, string) (domain.ReportRecord, bool, error)
	ListLatestDoneReportsForSessions(context.Context, []domain.SessionID) (map[domain.SessionID]domain.SessionDoneReport, error)
	ListSessionWorktrees(context.Context, domain.SessionID) ([]domain.SessionWorktreeRecord, error)
	GetSession(context.Context, domain.SessionID) (domain.SessionRecord, bool, error)
	ListSessions(context.Context, domain.ProjectID) ([]domain.SessionRecord, error)
	GetProject(context.Context, string) (domain.ProjectRecord, bool, error)
	AppendDecisionEntry(context.Context, domain.DecisionEntry, time.Time) (domain.DecisionEntry, domain.DecisionCall, error)
	AppendDecisionEntries(context.Context, []domain.DecisionEntry, time.Time) ([]domain.DecisionEntry, []domain.DecisionCall, error)
	SetSessionPlanFirstState(context.Context, domain.SessionID, domain.PlanFirstState) (bool, error)
	GetDecisionCall(context.Context, string) (domain.DecisionCall, bool, error)
	ListDecisionEntries(context.Context, string) ([]domain.DecisionEntry, error)
	ReprojectDecisionCall(context.Context, string) (domain.DecisionCall, bool, error)
	ListDecisionCallsForSession(context.Context, string, domain.SessionID, int) ([]domain.DecisionCall, error)
	ListDecisionCallsByState(context.Context, domain.DecisionCallState, int) ([]domain.DecisionCall, error)
	ListDecisionCallsForBoard(context.Context, time.Time) ([]domain.DecisionCall, error)
	ListDecisionStreams(context.Context) ([]domain.DecisionStream, error)
	ListDecisionStreamsFor(context.Context, []domain.SessionID) ([]domain.DecisionStream, error)
	SearchDecisionCalls(context.Context, string, domain.ProjectID, bool, int) ([]domain.DecisionCall, error)
	ListDecisionCallsByOriginTurn(context.Context, []string) ([]domain.DecisionCall, error)
	TurnByID(context.Context, string) (domain.ConversationTurn, error)
}

// Deps supplies the decision service's persistence, identity, clock and hooks.
type Deps struct {
	Store        Store
	HostID       string
	MutationGate *MutationGate
	MachineLabel func() string
	Now          func() time.Time
	NewID        func(prefix string) string
	OnAppended   func(domain.DecisionEntry)
}

// Service applies actor, validation and work-stream rules to ledger operations.
type Service struct {
	workspaceSnapshot        func(context.Context, string, []domain.SessionWorktreeRecord) (string, error)
	workspaceSnapshotDetails func(context.Context, string, []domain.SessionWorktreeRecord) (string, []domain.WorkspaceRepositoryCommit, error)

	store        Store
	hostID       string
	machineLabel func() string
	now          func() time.Time
	newID        func(string) string
	onAppended   func(domain.DecisionEntry)
	mutationGate *MutationGate
	fallbackMu   sync.RWMutex
	fallback     map[fallbackOutcomeGrant]struct{}
}

// MutationGate serializes standing-answer changes with delivery. The gate is
// shared by the service and deliverer, but scoped per call (or per plan-first
// owner) so one slow provider cannot block unrelated decisions.
type MutationGate struct {
	mu    sync.Mutex
	calls map[string]*callMutation
}

type callMutation struct {
	token chan struct{}
	refs  int
}

func (g *MutationGate) acquire(ctx context.Context, callID string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[string]*callMutation)
	}
	lock := g.calls[callID]
	if lock == nil {
		lock = &callMutation{token: make(chan struct{}, 1)}
		lock.token <- struct{}{}
		g.calls[callID] = lock
	}
	lock.refs++
	g.mu.Unlock()

	select {
	case <-ctx.Done():
		g.drop(callID, lock)
		return nil, ctx.Err()
	case <-lock.token:
		if err := ctx.Err(); err != nil {
			lock.token <- struct{}{}
			g.drop(callID, lock)
			return nil, err
		}
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			lock.token <- struct{}{}
			g.drop(callID, lock)
		})
	}, nil
}

func (g *MutationGate) drop(callID string, lock *callMutation) {
	g.mu.Lock()
	defer g.mu.Unlock()
	lock.refs--
	if lock.refs == 0 && g.calls[callID] == lock {
		delete(g.calls, callID)
	}
}

type fallbackOutcomeGrant struct {
	callID   string
	forEntry string
	session  domain.SessionID
}

// New constructs a decision service from its daemon-owned dependencies.
func New(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.NewID == nil {
		d.NewID = func(prefix string) string { return prefix + uuid.NewString() }
	}
	if d.MachineLabel == nil {
		d.MachineLabel = MachineLabel(d.HostID)
	}
	if d.MutationGate == nil {
		d.MutationGate = &MutationGate{}
	}
	return &Service{
		workspaceSnapshotDetails: workspacesnapshot.CaptureWithRepositories,
		store:                    d.Store, hostID: d.HostID, machineLabel: d.MachineLabel,
		now: d.Now, newID: d.NewID, onAppended: d.OnAppended,
		mutationGate: d.MutationGate,
		fallback:     make(map[fallbackOutcomeGrant]struct{}),
	}
}

// MachineLabel returns the hostname, falling back to the host ID when unavailable.
func MachineLabel(hostID string) func() string {
	return func() string {
		label, err := os.Hostname()
		if err != nil || strings.TrimSpace(label) == "" {
			return hostID
		}
		return label
	}
}

// Actor is either a calling session or the person using one of AO's surfaces.
type Actor struct {
	Session domain.SessionID
	Surface domain.RequestSurface
}

// RaiseInput contains the session-authored parts of a new decision call.
type RaiseInput struct {
	ResultReportID string

	Title     string
	Context   string
	Options   []domain.DecisionOption
	Links     []domain.DecisionLink
	Reference string
	// OriginTurnID is the turn the raising session's command counts for; kept only
	// for a team request, and not when that turn was stopped.
	OriginTurnID string
	// Urgency is blocking or can_wait; empty means can_wait.
	Urgency string
	// Kind is one of domain.DecisionKinds; required in observe mode.
	Kind string
	// Prediction is what the session would decide on its own. Required in
	// observe mode for kinds the project has not reserved; refused for
	// reserved kinds.
	Prediction *domain.DecisionPrediction
	// RecommendWhy says in one line why the recommended option is recommended.
	RecommendWhy string
	// Choose is domain.DecisionChooseSeveral when more than one option may be
	// right, and empty for a call that takes one.
	Choose string
}

// AnswerInput identifies an offered option or a person-authored alternative.
type AnswerInput struct {
	SeenResultRevision string

	Choice string
	Option int
	// Options are the picks of a domain.DecisionChoiceSeveral answer.
	Options []int
	Note    string
	// IdempotencyKey, when set, makes a repeat of the same attempt return the
	// answer already recorded instead of appending another.
	IdempotencyKey string
	// OnlyWhileNeedsYou refuses the answer unless the call is still in Needs
	// you. A decision card sets it: a card left on a screen after the call was
	// answered elsewhere must not change the binding answer. A retry of the
	// card's own recorded answer still succeeds (IdempotencyKey).
	OnlyWhileNeedsYou bool
}

// OutcomeInput records the result of carrying out a decision.
type OutcomeInput struct {
	ForEntry string
	Text     string
	Link     string
}

// Scope selects a decision list view.
type Scope string

// ScopeMine and ScopeNeedsYou are the supported decision list views.
const (
	ScopeMine     Scope = "mine"
	ScopeNeedsYou Scope = "needs_you"
	// ScopeDecided lists decisions made for the person that nobody overruled.
	ScopeDecided Scope = "decided"
)

// DecisionBoardDoneWindow is how long a non-retired Done call stays on the
// board after its outcome. Older Done calls remain searchable history.
const DecisionBoardDoneWindow = 7 * 24 * time.Hour

// DefaultDecisionSearchLimit and MaxDecisionSearchLimit bound one search page.
const (
	DefaultDecisionSearchLimit = 20
	MaxDecisionSearchLimit     = 100
)

// Board is the bounded live snapshot behind the Decisions page and its
// Needs-you count.
type Board struct {
	Calls         []domain.DecisionCall
	NeedsYouCount int
	ServingHostID string
	DoneSince     time.Time
}

// Detail combines a call read model with its immutable history.
type Detail struct {
	Call    domain.DecisionCall
	Entries []domain.DecisionEntry
}

// Raise validates and appends a new call owned by the acting session.
func (s *Service) Raise(ctx context.Context, actor Actor, input RaiseInput) (domain.DecisionCall, error) {
	session, err := s.actingSession(ctx, actor)
	if err != nil {
		return domain.DecisionCall{}, err
	}
	origin, err := s.callOrigin(ctx, session)
	if err != nil {
		return domain.DecisionCall{}, err
	}
	autonomy := origin.autonomy

	input = normalizeRaiseInput(input)
	if input.ResultReportID != "" {
		if len(input.Options) != 0 || input.RecommendWhy != "" {
			return domain.DecisionCall{}, invalidDecision(&domain.DecisionRuleError{Rule: "result_options_invalid", Message: "A result question sets its own choices. Leave out the options."})
		}
		input.Options = []domain.DecisionOption{{Label: "Accept result", Consequence: "Accepting this result won't merge it."}, {Label: "Request changes"}}
	}
	payload := domain.DecisionRaisedPayload{
		Title: input.Title, Context: input.Context, Options: input.Options, Links: input.Links,
		Reference: input.Reference, ProjectID: session.ProjectID, ProjectName: origin.projectName,
		StreamSessionID: origin.streamSessionID, StreamName: origin.streamName,
		MachineLabel: origin.machineLabel, OwnerSessionID: session.ID, OwnerSessionName: sessionName(session),
		Urgency: input.Urgency, Kind: domain.DecisionKindID(input.Kind), Prediction: input.Prediction,
		RecommendWhy: input.RecommendWhy, Choose: input.Choose,
	}
	if input.ResultReportID != "" {
		result, err := s.resultForReport(ctx, session, input.ResultReportID)
		if err != nil {
			return domain.DecisionCall{}, err
		}
		payload.Result = result
	}
	if session.Kind == domain.KindOrchestrator && domain.IsGoalStaffingCall(payload) {
		payload.OriginTurnID, err = s.unstoppedTurn(ctx, input.OriginTurnID)
		if err != nil {
			return domain.DecisionCall{}, err
		}
	}
	if payload.Urgency == "" {
		payload.Urgency = domain.DecisionUrgencyCanWait
	}
	payload.AutonomyMode = autonomy.EffectiveMode()
	payload.Reserved = payload.Kind != "" && autonomy.IsReserved(payload.Kind)
	if payload.Result != nil && len(payload.Result.Repositories) > 0 {
		raw, err := json.Marshal(payload)
		if err != nil {
			return domain.DecisionCall{}, err
		}
		if len(raw) > domain.MaxDecisionSyncPayloadBytes {
			payload.Result.Repositories = nil
		}
	}
	if err := domain.ValidateDecisionRaise(payload); err != nil {
		return domain.DecisionCall{}, invalidDecision(err)
	}
	if err := checkRaisePolicy(payload); err != nil {
		return domain.DecisionCall{}, err
	}
	var pendingPlanCall domain.DecisionCall
	var hasPendingPlanCall bool
	if isPlanFirstCall(domain.DecisionCall{Raised: payload}) {
		unlock, err := s.mutationGate.acquire(ctx, planFirstMutationKey(session.ID))
		if err != nil {
			return domain.DecisionCall{}, err
		}
		defer unlock()
		if err := s.holdPlanFirstOwnerGate(ctx, session.ID, domain.PlanFirstPending); err != nil {
			return domain.DecisionCall{}, err
		}
		pendingPlanCall, hasPendingPlanCall, err = s.pendingPlanFirstCall(ctx, session.ID)
		if err != nil {
			return domain.DecisionCall{}, err
		}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return domain.DecisionCall{}, err
	}
	now := s.now().UTC()
	callID := s.newID("dec_")
	entry := domain.DecisionEntry{
		ID: s.newID("dent_"), Origin: s.hostID, CallID: callID,
		Kind: domain.DecisionKindRaised, Payload: raw, WrittenAt: now,
		AuthorKind: domain.DecisionAuthorSession, AuthorSession: session.ID,
	}
	if hasPendingPlanCall {
		withdrawn, err := json.Marshal(struct{}{})
		if err != nil {
			return domain.DecisionCall{}, err
		}
		withdrawal := domain.DecisionEntry{
			ID: s.newID("dent_"), Origin: s.hostID, CallID: pendingPlanCall.ID,
			Kind: domain.DecisionKindWithdrawn, Payload: withdrawn, WrittenAt: now,
			AuthorKind: domain.DecisionAuthorSession, AuthorSession: session.ID,
		}
		stored, calls, err := s.store.AppendDecisionEntries(ctx, []domain.DecisionEntry{entry, withdrawal}, now)
		if err != nil {
			return domain.DecisionCall{}, err
		}
		if s.onAppended != nil {
			for _, appended := range stored {
				s.onAppended(appended)
			}
		}
		s.setResultsFreshness(ctx, calls[:1])
		return calls[0], nil
	}
	stored, call, err := s.store.AppendDecisionEntry(ctx, entry, now)
	if err != nil {
		return domain.DecisionCall{}, err
	}
	if s.onAppended != nil {
		s.onAppended(stored)
	}
	result := []domain.DecisionCall{call}
	s.setResultsFreshness(ctx, result)
	return result[0], nil
}

// actingSession returns the calling session for an operation only a session
// may perform on this machine's ledger.
func (s *Service) actingSession(ctx context.Context, actor Actor) (domain.SessionRecord, error) {
	if actor.Session == "" {
		return domain.SessionRecord{}, apierr.Invalid("DECISION_SESSION_REQUIRED", "This needs a session. Run it from inside a session.", nil)
	}
	if s.hostID == "" {
		return domain.SessionRecord{}, apierr.Unavailable("DECISION_HOST_UNKNOWN", "This machine has no identity yet, so it cannot record decisions.")
	}
	session, ok, err := s.store.GetSession(ctx, actor.Session)
	if err != nil {
		return domain.SessionRecord{}, err
	}
	if !ok {
		return domain.SessionRecord{}, apierr.NotFound("SESSION_NOT_FOUND", "Unknown session")
	}
	return session, nil
}

// origin is what Orchestrator, never the session, records about where a new
// call came from, plus the project's autonomy policy at that moment.
type origin struct {
	projectName     string
	streamSessionID domain.SessionID
	streamName      string
	machineLabel    string
	autonomy        domain.AutonomyConfig
}

func (s *Service) callOrigin(ctx context.Context, session domain.SessionRecord) (origin, error) {
	result := origin{machineLabel: s.machineLabel()}
	if session.ProjectID == "" {
		return result, nil
	}
	project, found, err := s.store.GetProject(ctx, string(session.ProjectID))
	if err != nil {
		return origin{}, err
	}
	result.projectName = string(session.ProjectID)
	if found {
		if project.DisplayName != "" {
			result.projectName = project.DisplayName
		}
		result.autonomy = project.Config.Autonomy
	}
	sessions, err := s.store.ListSessions(ctx, session.ProjectID)
	if err != nil {
		return origin{}, err
	}
	if stream, found := domain.DeriveDecisionStream(session.ID, sessions); found {
		result.streamSessionID = stream.ID
		result.streamName = sessionName(stream)
	}
	return result, nil
}

// checkRaisePolicy applies the project's autonomy policy, already snapshotted
// into the payload, to a call that passed the shape rules.
//
// A call without a kind is accepted in every mode. Standing instructions are
// built when a session starts, so a session that started before the project
// switched to observe mode has never been told to pass one; refusing its
// calls would block it on a policy it cannot see. Sessions that know the
// policy always pass a kind, and the observe readout skips calls without one.
func checkRaisePolicy(p domain.DecisionRaisedPayload) error {
	observe := p.AutonomyMode == domain.AutonomyObserve
	if p.Reserved && p.Prediction != nil {
		kind, _ := domain.LookupDecisionKind(string(p.Kind))
		return policyRule("prediction_on_reserved", fmt.Sprintf("%q is reserved for the person in this project. Drop --would-decide.", kind.Label))
	}
	if observe && p.Kind != "" && !p.Reserved && p.Prediction == nil {
		return policyRule("prediction_required", "This project is in observe mode. Say what you would have decided with --would-decide, --why and --undo.")
	}
	return nil
}

func policyRule(rule, message string) error {
	return invalidDecision(&domain.DecisionRuleError{Rule: rule, Message: message})
}

// KindPolicy is one decision kind and whether a project reserves it.
type KindPolicy struct {
	ID                domain.DecisionKindID
	Label             string
	Reserved          bool
	ReservedByDefault bool
}

// Policy is a project's autonomy mode and its view of every decision kind.
type Policy struct {
	ProjectID domain.ProjectID
	Mode      domain.AutonomyMode
	Kinds     []KindPolicy
}

// Kinds returns the autonomy policy for the calling session's project, or
// for the named project when the person asks.
func (s *Service) Kinds(ctx context.Context, actor Actor, projectID domain.ProjectID) (Policy, error) {
	projectID, autonomy, err := s.projectAutonomy(ctx, actor, projectID)
	if err != nil {
		return Policy{}, err
	}
	kinds := domain.DecisionKinds()
	policy := Policy{ProjectID: projectID, Mode: autonomy.EffectiveMode(), Kinds: make([]KindPolicy, len(kinds))}
	for i, kind := range kinds {
		policy.Kinds[i] = KindPolicy{ID: kind.ID, Label: kind.Label, Reserved: autonomy.IsReserved(kind.ID), ReservedByDefault: kind.ReservedByDefault}
	}
	return policy, nil
}

// projectAutonomy resolves which project a policy read is about: a calling
// session always gets its own project; the person must name one.
func (s *Service) projectAutonomy(ctx context.Context, actor Actor, projectID domain.ProjectID) (domain.ProjectID, domain.AutonomyConfig, error) {
	if actor.Session != "" {
		var err error
		if projectID, _, err = s.actorProject(ctx, actor); err != nil {
			return "", domain.AutonomyConfig{}, err
		}
	} else if projectID == "" {
		return "", domain.AutonomyConfig{}, apierr.Invalid("DECISION_PROJECT_REQUIRED", "Name the project with --project.", nil)
	}
	if projectID == "" {
		return "", domain.AutonomyConfig{}, nil
	}
	project, found, err := s.store.GetProject(ctx, string(projectID))
	if err != nil {
		return "", domain.AutonomyConfig{}, err
	}
	if !found {
		return "", domain.AutonomyConfig{}, apierr.NotFound("PROJECT_NOT_FOUND", "Unknown project")
	}
	return projectID, project.Config.Autonomy, nil
}

// Get returns one call and its ordered ledger history.
func (s *Service) Get(ctx context.Context, callID string) (Detail, error) {
	call, ok, err := s.store.GetDecisionCall(ctx, callID)
	if err != nil {
		return Detail{}, err
	}
	if !ok {
		return Detail{}, apierr.NotFound("DECISION_NOT_FOUND", "Unknown call")
	}
	entries, err := s.store.ListDecisionEntries(ctx, callID)
	if err != nil {
		return Detail{}, err
	}
	calls, err := s.withOwnStreams(ctx, []domain.DecisionCall{call})
	if err != nil {
		return Detail{}, err
	}
	return Detail{Call: calls[0], Entries: entries}, nil
}

// Answer records the person's standing answer to an open call.
func (s *Service) Answer(ctx context.Context, actor Actor, callID string, input AnswerInput) (domain.DecisionCall, error) {
	call, unlock, err := s.lockedCall(ctx, callID)
	if err != nil {
		return domain.DecisionCall{}, err
	}
	defer unlock()
	if actor.Session != "" {
		return domain.DecisionCall{}, personOnly()
	}
	// Holding the call's lock, a retry of an attempt the daemon already recorded
	// (its response was lost) sees that entry and returns the call as it is.
	if err := domain.ValidateDecisionIdempotencyKey(input.IdempotencyKey); err != nil {
		return domain.DecisionCall{}, invalidDecision(err)
	}
	if recorded, err := s.answeredWithKey(ctx, call.ID, input.IdempotencyKey); err != nil || recorded {
		if err != nil {
			return domain.DecisionCall{}, err
		}
		result := []domain.DecisionCall{call}
		s.setResultsFreshness(ctx, result)
		return result[0], nil
	}
	if call.Decided != nil {
		return domain.DecisionCall{}, apierr.Conflict("DECISION_NOT_A_QUESTION", "This is a decision made for you, not a question. Overrule it instead.", nil)
	}
	if err := s.rejectSupersededPlanCall(ctx, call); err != nil {
		return domain.DecisionCall{}, err
	}
	if input.OnlyWhileNeedsYou && call.State != domain.DecisionStateNeedsYou {
		return domain.DecisionCall{}, wrongState(call, `This call is no longer waiting for an answer. Its state is "%s".`)
	}
	if call.State != domain.DecisionStateNeedsYou && call.State != domain.DecisionStateInProgress && call.State != domain.DecisionStateDismissed {
		return domain.DecisionCall{}, wrongState(call, `This call is closed. Its state is "%s".`)
	}
	payload := domain.NormalizeDecisionAnswer(domain.DecisionAnsweredPayload{
		Choice: input.Choice, Option: input.Option, Options: input.Options,
		Note: strings.TrimSpace(input.Note), SeenResultRevision: input.SeenResultRevision,
	})
	if input.IdempotencyKey != "" {
		payload.IdempotencyKeyDigest = domain.DecisionIdempotencyKeyDigest(input.IdempotencyKey)
	}
	if err := domain.ValidateDecisionAnswer(len(call.Raised.Options), payload); err != nil {
		return domain.DecisionCall{}, invalidDecision(err)
	}
	if payload.Choice == domain.DecisionChoiceSeveral && !call.TakesSeveral() {
		return domain.DecisionCall{}, invalidDecision(&domain.DecisionRuleError{Rule: "one_answer_only", Message: "This call takes one answer. Pick one option."})
	}
	if call.Raised.Result != nil && call.Origin == s.hostID && payload.Choice == domain.DecisionChoiceOption && payload.Option == 1 && payload.SeenResultRevision != "" {
		current, captureErr := s.resultRevision(ctx, call.Raised.Result.SessionID)
		outdated, err := resultRevisionOutdated(payload.SeenResultRevision, call.Raised.Result.WorkspaceRevision, current, captureErr)
		if err != nil {
			return domain.DecisionCall{}, err
		}
		if outdated {
			return domain.DecisionCall{}, apierr.Conflict("DECISION_RESULT_OUTDATED", "The result changed after you accepted it.", nil)
		}
	}
	if err := s.holdPlanFirstGate(ctx, call, planFirstStateBeforeDelivery(payload)); err != nil {
		return domain.DecisionCall{}, err
	}
	return s.append(ctx, actor, call.ID, domain.DecisionKindAnswered, payload)
}

// answeredWithKey reports whether the call already has an answer recorded
// under this idempotency key. An empty key never matches.
func (s *Service) answeredWithKey(ctx context.Context, callID, key string) (bool, error) {
	if key == "" {
		return false, nil
	}
	entries, err := s.store.ListDecisionEntries(ctx, callID)
	if err != nil {
		return false, errors.Errorf("read decision entries: %w", err)
	}
	digest := domain.DecisionIdempotencyKeyDigest(key)
	for _, entry := range entries {
		if entry.Kind != domain.DecisionKindAnswered {
			continue
		}
		var payload domain.DecisionAnsweredPayload
		if json.Unmarshal(entry.Payload, &payload) == nil && payload.KeyDigest() == digest {
			return true, nil
		}
	}
	return false, nil
}

// Dismiss records that the person declined to choose from a pending call.
func (s *Service) Dismiss(ctx context.Context, actor Actor, callID, note string) (domain.DecisionCall, error) {
	call, unlock, err := s.lockedCall(ctx, callID)
	if err != nil {
		return domain.DecisionCall{}, err
	}
	defer unlock()
	if actor.Session != "" {
		return domain.DecisionCall{}, personOnly()
	}
	if err := s.rejectSupersededPlanCall(ctx, call); err != nil {
		return domain.DecisionCall{}, err
	}
	if call.State != domain.DecisionStateNeedsYou {
		return domain.DecisionCall{}, wrongState(call, `Only a call in "Needs you" can be dismissed. This one is "%s".`)
	}
	note = strings.TrimSpace(note)
	if err := domain.ValidateDecisionNote(note); err != nil {
		return domain.DecisionCall{}, invalidDecision(err)
	}
	if err := s.holdPlanFirstGate(ctx, call, domain.PlanFirstDeclined); err != nil {
		return domain.DecisionCall{}, err
	}
	return s.append(ctx, actor, call.ID, domain.DecisionKindDismissed, domain.DecisionDismissedPayload{Note: note})
}

// holdPlanFirstGate closes a previously approved gate before the changed
// ledger entry is appended. If the append then fails, the session stays safely
// blocked until the person retries instead of implementing a superseded plan.
func (s *Service) holdPlanFirstGate(ctx context.Context, call domain.DecisionCall, next domain.PlanFirstState) error {
	if !isPlanFirstCall(call) {
		return nil
	}
	return s.holdPlanFirstOwnerGate(ctx, call.Raised.OwnerSessionID, next)
}

func (s *Service) holdPlanFirstOwnerGate(ctx context.Context, ownerID domain.SessionID, next domain.PlanFirstState) error {
	owner, ok, err := s.store.GetSession(ctx, ownerID)
	if err != nil {
		return err
	}
	if !ok || !owner.PlanFirstState.Enabled() {
		return nil
	}
	updated, err := s.store.SetSessionPlanFirstState(ctx, owner.ID, next)
	if err != nil {
		return err
	}
	if !updated {
		return errors.New("plan-first owner session no longer exists")
	}
	return nil
}

func planFirstStateBeforeDelivery(answer domain.DecisionAnsweredPayload) domain.PlanFirstState {
	if answer.Choice == domain.DecisionChoiceOption && answer.Option == 3 {
		return domain.PlanFirstDeclined
	}
	return domain.PlanFirstPending
}

func (s *Service) rejectSupersededPlanCall(ctx context.Context, call domain.DecisionCall) error {
	if !isPlanFirstCall(call) {
		return nil
	}
	current, found, err := newestPlanFirstCall(ctx, s.store, call.Origin, call.Raised.OwnerSessionID)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("plan-first owner has no current call")
	}
	if current.ID != call.ID {
		return apierr.Conflict(
			"DECISION_SUPERSEDED",
			"A newer plan decision replaced this call. Answer the latest plan decision instead.",
			map[string]any{"currentCallId": current.ID},
		)
	}
	return nil
}

func (s *Service) pendingPlanFirstCall(ctx context.Context, ownerID domain.SessionID) (domain.DecisionCall, bool, error) {
	current, found, err := newestPlanFirstCall(ctx, s.store, s.hostID, ownerID)
	if err != nil || !found || current.State != domain.DecisionStateNeedsYou {
		return domain.DecisionCall{}, false, err
	}
	return current, true, nil
}

// RecordOutcome closes an in-progress call with the result of carrying it out.
func (s *Service) RecordOutcome(ctx context.Context, actor Actor, callID string, input OutcomeInput) (domain.DecisionCall, error) {
	call, unlock, err := s.lockedCall(ctx, callID)
	if err != nil {
		return domain.DecisionCall{}, err
	}
	defer unlock()
	input.ForEntry = strings.TrimSpace(input.ForEntry)
	if call.State == domain.DecisionStateDecided && call.Decided != nil {
		return s.closeStandingDecision(ctx, actor, call, input)
	}
	if actor.Session != "" && !s.mayClose(call, input.ForEntry, actor.Session) {
		return domain.DecisionCall{}, s.refuseSession(call)
	}
	// A call the system closed because its session ended still takes the real
	// outcome, from that session restored or from the person.
	if call.State != domain.DecisionStateInProgress && !call.ClosedBySessionEnd() {
		return domain.DecisionCall{}, wrongState(call, `An outcome can be recorded once a call is "In progress". This one is "%s".`)
	}
	if input.ForEntry != "" && input.ForEntry != call.StandingEntryID {
		return domain.DecisionCall{}, answerChanged(call)
	}
	if actor.Session != "" && input.ForEntry == "" {
		return domain.DecisionCall{}, answerChanged(call)
	}
	if input.ForEntry == "" {
		input.ForEntry = call.StandingEntryID
	}
	payload := domain.DecisionOutcomePayload{ForEntry: input.ForEntry, Text: strings.TrimSpace(input.Text), Link: strings.TrimSpace(input.Link)}
	if err := domain.ValidateDecisionOutcome(payload); err != nil {
		return domain.DecisionCall{}, invalidDecision(err)
	}
	completed, err := s.append(ctx, actor, call.ID, domain.DecisionKindOutcome, payload)
	if err == nil && actor.Session != "" {
		s.RevokeFallbackOutcome(call.ID, payload.ForEntry, actor.Session)
	}
	return completed, err
}

// Withdraw closes a pending call at the owning session's request.
func (s *Service) Withdraw(ctx context.Context, actor Actor, callID string) (domain.DecisionCall, error) {
	call, unlock, err := s.lockedCall(ctx, callID)
	if err != nil {
		return domain.DecisionCall{}, err
	}
	defer unlock()
	if !s.owns(call, actor.Session) {
		return domain.DecisionCall{}, s.refuseSession(call)
	}
	if call.State != domain.DecisionStateNeedsYou {
		return domain.DecisionCall{}, wrongState(call, `Only a call in "Needs you" can be withdrawn. This one is "%s".`)
	}
	return s.append(ctx, actor, call.ID, domain.DecisionKindWithdrawn, struct{}{})
}

// Retire changes whether a completed call still applies.
func (s *Service) Retire(ctx context.Context, actor Actor, callID string, retired bool) (domain.DecisionCall, error) {
	call, unlock, err := s.lockedCall(ctx, callID)
	if err != nil {
		return domain.DecisionCall{}, err
	}
	defer unlock()
	if actor.Session != "" {
		return domain.DecisionCall{}, personOnly()
	}
	if call.State != domain.DecisionStateDone {
		return domain.DecisionCall{}, wrongState(call, `Only a finished call can be marked "no longer applies". This one is "%s".`)
	}
	return s.append(ctx, actor, call.ID, domain.DecisionKindRetired, domain.DecisionRetiredPayload{Retired: retired})
}

// List returns calls in the requested actor-relative scope.
func (s *Service) List(ctx context.Context, actor Actor, scope Scope) ([]domain.DecisionCall, error) {
	var calls []domain.DecisionCall
	var err error
	switch scope {
	case ScopeMine:
		if actor.Session == "" {
			return nil, apierr.Invalid("DECISION_SESSION_REQUIRED", "This needs a session. Run it from inside a session.", nil)
		}
		calls, err = s.store.ListDecisionCallsForSession(ctx, s.hostID, actor.Session, -1)
	case ScopeNeedsYou:
		calls, err = s.store.ListDecisionCallsByState(ctx, domain.DecisionStateNeedsYou, -1)
	case ScopeDecided:
		calls, err = s.store.ListDecisionCallsByState(ctx, domain.DecisionStateDecided, -1)
	default:
		return nil, apierr.Invalid("DECISION_SCOPE_INVALID", "Unknown scope.", nil)
	}
	if err != nil {
		return nil, err
	}
	return s.withOwnStreams(ctx, calls)
}

// Board returns every active call plus non-retired Done calls from the last
// seven days, labelled only from what each call recorded.
func (s *Service) Board(ctx context.Context) (Board, error) {
	since := s.now().UTC().Add(-DecisionBoardDoneWindow)
	calls, err := s.store.ListDecisionCallsForBoard(ctx, since)
	if err != nil {
		return Board{}, err
	}
	calls, err = s.withOwnStreams(ctx, calls)
	if err != nil {
		return Board{}, err
	}
	if calls == nil {
		calls = []domain.DecisionCall{}
	}
	board := Board{Calls: calls, ServingHostID: s.hostID, DoneSince: since}
	for _, call := range calls {
		if call.State == domain.DecisionStateNeedsYou {
			board.NeedsYouCount++
		}
	}
	return board, nil
}

// Search returns up to limit text matches across every state and age, with
// the actor's project ranked first. A non-positive limit uses the default.
func (s *Service) Search(ctx context.Context, actor Actor, query string, limit int) ([]domain.DecisionCall, error) {
	if strings.TrimSpace(query) == "" {
		return nil, apierr.Invalid("DECISION_QUERY_REQUIRED", "Say what to search for.", nil)
	}
	project, hasProject, err := s.actorProject(ctx, actor)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = DefaultDecisionSearchLimit
	}
	limit = min(limit, MaxDecisionSearchLimit)
	calls, err := s.store.SearchDecisionCalls(ctx, query, project, hasProject, limit)
	if err != nil {
		return nil, err
	}
	calls, err = s.withOwnStreams(ctx, calls)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(calls, func(i, j int) bool {
		iSame := hasProject && calls[i].Raised.ProjectID == project
		jSame := hasProject && calls[j].Raised.ProjectID == project
		if iSame != jSame {
			return iSame
		}
		if calls[i].Retired != calls[j].Retired {
			return !calls[i].Retired
		}
		return false
	})
	return calls, nil
}

func (s *Service) withOwnStreams(ctx context.Context, calls []domain.DecisionCall) ([]domain.DecisionCall, error) {
	if len(calls) == 0 {
		return nil, nil
	}
	seen := make(map[domain.SessionID]bool, len(calls))
	sessions := make([]domain.SessionID, 0, len(calls))
	for _, call := range calls {
		session := call.Raised.StreamSessionID
		if session == "" {
			session = call.Raised.OwnerSessionID
		}
		if session != "" && !seen[session] {
			seen[session] = true
			sessions = append(sessions, session)
		}
	}
	const batchSize = 500
	var streams []domain.DecisionStream
	for start := 0; start < len(sessions); start += batchSize {
		batch, err := s.store.ListDecisionStreamsFor(ctx, sessions[start:min(start+batchSize, len(sessions))])
		if err != nil {
			return nil, err
		}
		streams = append(streams, batch...)
	}
	calls = domain.AssignDecisionStreams(calls, streams)
	s.setResultsFreshness(ctx, calls)
	return calls, nil
}

func (s *Service) actorProject(ctx context.Context, actor Actor) (domain.ProjectID, bool, error) {
	if actor.Session == "" {
		return "", false, nil
	}
	session, ok, err := s.store.GetSession(ctx, actor.Session)
	if err != nil {
		return "", false, err
	}
	if !ok {
		return "", false, apierr.NotFound("SESSION_NOT_FOUND", "Unknown session")
	}
	return session.ProjectID, true, nil
}

func (s *Service) call(ctx context.Context, callID string) (domain.DecisionCall, error) {
	call, ok, err := s.store.GetDecisionCall(ctx, callID)
	if err != nil {
		return domain.DecisionCall{}, err
	}
	if !ok {
		return domain.DecisionCall{}, apierr.NotFound("DECISION_NOT_FOUND", "Unknown call")
	}
	return call, nil
}

// lockedCall first reads under the ordinary call gate. Plan calls then switch
// to their owner's shared gate and reload, so replacement calls cannot race an
// earlier delivery. Ordinary calls keep one read and their independent gate.
func (s *Service) lockedCall(ctx context.Context, callID string) (domain.DecisionCall, func(), error) {
	unlock, err := s.mutationGate.acquire(ctx, "call:"+callID)
	if err != nil {
		return domain.DecisionCall{}, nil, err
	}
	initial, err := s.call(ctx, callID)
	if err != nil {
		unlock()
		return domain.DecisionCall{}, nil, err
	}
	if !isPlanFirstCall(initial) {
		return initial, unlock, nil
	}
	unlock()
	unlock, err = s.mutationGate.acquire(ctx, decisionMutationKey(initial))
	if err != nil {
		return domain.DecisionCall{}, nil, err
	}
	current, err := s.call(ctx, callID)
	if err != nil {
		unlock()
		return domain.DecisionCall{}, nil, err
	}
	return current, unlock, nil
}

func decisionMutationKey(call domain.DecisionCall) string {
	if isPlanFirstCall(call) {
		return planFirstMutationKey(call.Raised.OwnerSessionID)
	}
	return "call:" + call.ID
}

func planFirstMutationKey(owner domain.SessionID) string {
	return "plan:" + string(owner)
}

type planFirstCallStore interface {
	ListDecisionCallsForSession(context.Context, string, domain.SessionID, int) ([]domain.DecisionCall, error)
}

// newestPlanFirstCall returns the owner's plan protocol call with the newest
// raised-entry ledger stamp. The store supplies calls in that order.
func newestPlanFirstCall(ctx context.Context, store planFirstCallStore, origin string, owner domain.SessionID) (domain.DecisionCall, bool, error) {
	calls, err := store.ListDecisionCallsForSession(ctx, origin, owner, -1)
	if err != nil {
		return domain.DecisionCall{}, false, err
	}
	for _, call := range calls {
		if call.Raised.OwnerSessionID == owner && isPlanFirstCall(call) {
			return call, true, nil
		}
	}
	return domain.DecisionCall{}, false, nil
}

func (s *Service) append(ctx context.Context, actor Actor, callID string, kind domain.DecisionEntryKind, payload any) (domain.DecisionCall, error) {
	entry := domain.DecisionEntry{CallID: callID, Kind: kind}
	if actor.Session != "" {
		entry.AuthorKind = domain.DecisionAuthorSession
		entry.AuthorSession = actor.Session
	} else {
		entry.AuthorKind = domain.DecisionAuthorPerson
		entry.AuthorSurface = actor.Surface
	}
	return s.write(ctx, entry, payload)
}

// write stamps an entry whose call, kind and author are set, and appends it.
func (s *Service) write(ctx context.Context, entry domain.DecisionEntry, payload any) (domain.DecisionCall, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return domain.DecisionCall{}, err
	}
	now := s.now().UTC()
	entry.ID, entry.Origin, entry.Payload, entry.WrittenAt = s.newID("dent_"), s.hostID, raw, now
	stored, call, err := s.store.AppendDecisionEntry(ctx, entry, now)
	if err != nil {
		return domain.DecisionCall{}, err
	}
	if s.onAppended != nil {
		s.onAppended(stored)
	}
	result := []domain.DecisionCall{call}
	s.setResultsFreshness(ctx, result)
	return result[0], nil
}

func (s *Service) owns(call domain.DecisionCall, session domain.SessionID) bool {
	return session != "" && call.Origin == s.hostID && call.Raised.OwnerSessionID == session
}

func (s *Service) mayClose(call domain.DecisionCall, forEntry string, session domain.SessionID) bool {
	return call.Origin == s.hostID && (call.Raised.OwnerSessionID == session ||
		(forEntry == call.StandingEntryID && call.DeliveredTo == session) ||
		s.fallbackOutcomeAllowed(call.ID, forEntry, session))
}

// AuthorizeFallbackOutcome grants the selected fallback session temporary
// authority while delivery acceptance and the durable delivery entry are in flight.
// It reports whether this attempt created the grant, so a failed retry cannot
// revoke authority retained from an earlier accepted send.
func (s *Service) AuthorizeFallbackOutcome(callID, forEntry string, session domain.SessionID) bool {
	s.fallbackMu.Lock()
	defer s.fallbackMu.Unlock()
	key := fallbackOutcomeGrant{callID: callID, forEntry: forEntry, session: session}
	if _, exists := s.fallback[key]; exists {
		return false
	}
	s.fallback[key] = struct{}{}
	return true
}

// RevokeFallbackOutcome removes one answer-scoped temporary fallback grant.
func (s *Service) RevokeFallbackOutcome(callID, forEntry string, session domain.SessionID) {
	s.fallbackMu.Lock()
	defer s.fallbackMu.Unlock()
	delete(s.fallback, fallbackOutcomeGrant{callID: callID, forEntry: forEntry, session: session})
}

func (s *Service) fallbackOutcomeAllowed(callID, forEntry string, session domain.SessionID) bool {
	s.fallbackMu.RLock()
	defer s.fallbackMu.RUnlock()
	_, ok := s.fallback[fallbackOutcomeGrant{callID: callID, forEntry: forEntry, session: session}]
	return session != "" && forEntry != "" && ok
}

func personOnly() error {
	return apierr.Forbidden("DECISION_PERSON_ONLY", "Only the person can answer, dismiss or retire a call. A session cannot.")
}

func notOwner() error {
	return apierr.Forbidden("DECISION_NOT_OWNER", "Only the session that raised this call can do that.")
}

// refuseSession refuses a session acting on a call it does not own. A call
// raised on another machine names that machine, so the person and the agent
// know why and where the action belongs.
func (s *Service) refuseSession(call domain.DecisionCall) error {
	if call.Origin == s.hostID {
		return notOwner()
	}
	machine := strings.TrimSpace(call.Raised.MachineLabel)
	if machine == "" {
		machine = call.Origin
	}
	return apierr.New(apierr.KindForbidden, "DECISION_OTHER_MACHINE",
		"This call belongs to a session on "+machine+". Only that session can do this.",
		map[string]any{"origin": call.Origin, "machine": machine})
}

func wrongState(call domain.DecisionCall, message string) error {
	return apierr.Conflict("DECISION_WRONG_STATE", fmt.Sprintf(message, call.State.Label()), map[string]any{"state": call.State})
}

func answerChanged(call domain.DecisionCall) error {
	return apierr.Conflict(
		"DECISION_ANSWER_CHANGED",
		"The decision changed before this outcome was recorded. Review the latest answer and carry that out.",
		map[string]any{"answerEntryId": call.StandingEntryID},
	)
}

func sessionName(session domain.SessionRecord) string {
	if session.DisplayName != "" {
		return session.DisplayName
	}
	return string(session.ID)
}

func normalizeRaiseInput(input RaiseInput) RaiseInput {
	input.Title = strings.TrimSpace(input.Title)
	input.Context = strings.TrimSpace(input.Context)
	input.RecommendWhy = strings.TrimSpace(input.RecommendWhy)
	input.Reference = strings.TrimSpace(input.Reference)
	options := make([]domain.DecisionOption, len(input.Options))
	for i, option := range input.Options {
		option.Label = strings.TrimSpace(option.Label)
		option.Consequence = strings.TrimSpace(option.Consequence)
		options[i] = option
	}
	input.Options = options
	links := make([]domain.DecisionLink, len(input.Links))
	for i, link := range input.Links {
		link.Label = strings.TrimSpace(link.Label)
		link.URL = strings.TrimSpace(link.URL)
		links[i] = link
	}
	input.Links = links
	input.Urgency = strings.TrimSpace(input.Urgency)
	input.Choose = strings.TrimSpace(input.Choose)
	input.Kind = strings.TrimSpace(input.Kind)
	if input.Prediction != nil {
		prediction := *input.Prediction
		prediction.Why = strings.TrimSpace(prediction.Why)
		prediction.Undo = strings.TrimSpace(prediction.Undo)
		input.Prediction = &prediction
	}
	return input
}

func invalidDecision(err error) error {
	var rule *domain.DecisionRuleError
	if errors.As(err, &rule) {
		return apierr.Invalid("DECISION_INVALID", rule.Message, map[string]any{"rule": rule.Rule})
	}
	return err
}

func resultRevisionOutdated(seen, stored, current string, captureErr error) (bool, error) {
	if seen == "" || errors.Is(captureErr, workspacesnapshot.ErrDirty) {
		return true, nil
	}
	if captureErr != nil {
		return false, captureErr
	}
	return seen != stored || current != stored || current == "", nil
}

func (s *Service) resultRevision(ctx context.Context, id domain.SessionID) (string, error) {
	revision, _, err := s.resultSnapshot(ctx, id)
	return revision, err
}

func (s *Service) resultSnapshot(ctx context.Context, id domain.SessionID) (string, []domain.WorkspaceRepositoryCommit, error) {
	if s.workspaceSnapshot != nil {
		revision, err := captureResultRevision(ctx, s.store, s.workspaceSnapshot, id)
		return revision, nil, err
	}
	var repositories []domain.WorkspaceRepositoryCommit
	revision, err := captureResultRevision(ctx, s.store, func(ctx context.Context, root string, rows []domain.SessionWorktreeRecord) (string, error) {
		var err error
		var revision string
		revision, repositories, err = s.workspaceSnapshotDetails(ctx, root, rows)
		return revision, err
	}, id)
	return revision, repositories, err
}

func captureResultRevision(ctx context.Context, store interface {
	GetSession(context.Context, domain.SessionID) (domain.SessionRecord, bool, error)
	ListSessionWorktrees(context.Context, domain.SessionID) ([]domain.SessionWorktreeRecord, error)
}, capture func(context.Context, string, []domain.SessionWorktreeRecord) (string, error), id domain.SessionID) (string, error) {
	session, found, err := store.GetSession(ctx, id)
	if err != nil {
		return "", err
	}
	if !found {
		return "", errors.New("result session unavailable")
	}
	rows, err := store.ListSessionWorktrees(ctx, id)
	if err != nil {
		return "", err
	}
	return capture(ctx, session.Metadata.WorkspacePath, rows)
}

func (s *Service) resultForReport(ctx context.Context, caller domain.SessionRecord, id string) (*domain.DecisionResult, error) {
	report, found, err := s.store.GetReport(ctx, id)
	if err != nil {
		return nil, err
	}
	if !found || report.State != domain.ReportDone {
		return nil, apierr.Invalid("DECISION_RESULT_INVALID", "Result report is unavailable.", nil)
	}
	session, found, err := s.store.GetSession(ctx, report.SessionID)
	if err != nil {
		return nil, err
	}
	// A starter that is no longer the manager may still hold an older report.
	started := session.ParentSessionID == caller.ID && (session.ParentHostID == "" || session.ParentHostID == s.hostID)
	if !found || (session.ID != caller.ID && session.Manager() != caller.ID && !started) {
		return nil, apierr.Invalid("DECISION_RESULT_INVALID", "Result report is unavailable.", nil)
	}
	latest, err := s.store.ListLatestDoneReportsForSessions(ctx, []domain.SessionID{session.ID})
	if err != nil {
		return nil, err
	}
	if result, ok := latest[session.ID]; !ok || result.ID != report.ID || result.Superseded {
		return nil, apierr.Invalid("DECISION_RESULT_INVALID", "Result report is unavailable.", nil)
	}
	revision, repositories, err := s.resultSnapshot(ctx, session.ID)
	if errors.Is(err, workspacesnapshot.ErrDirty) {
		return nil, apierr.Invalid("DECISION_RESULT_INVALID", "Run the checks again and report done, then raise the question.", nil)
	}
	if err != nil {
		return nil, err
	}
	if revision == "" {
		return nil, errors.New("result revision unavailable")
	}
	if report.Verification != nil && (report.Verification.WorkspaceRevision == "" || report.Verification.WorkspaceRevision != revision) {
		return nil, apierr.Invalid("DECISION_RESULT_INVALID", "Run the checks again and report done, then raise the question.", nil)
	}
	result := &domain.DecisionResult{SessionID: session.ID, SessionName: sessionName(session), ReportID: report.ID, WorkspaceRevision: revision, Repositories: repositories}
	if report.Verification != nil {
		result.Evidence = report.Verification.Evidence
		result.VerificationState = report.Verification.State
	}
	return result, nil
}

func (s *Service) setResultsFreshness(ctx context.Context, calls []domain.DecisionCall) {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	type revisionResult struct {
		revision     string
		repositories []domain.WorkspaceRepositoryCommit
		err          error
	}
	seen := make(map[domain.SessionID]revisionResult)
	for i := range calls {
		call := &calls[i]
		if call.Raised.Result == nil {
			continue
		}
		call.ResultFreshness = "unknown"
		call.ResultCurrentRepositories = nil
		if call.Origin != s.hostID || (call.State != domain.DecisionStateNeedsYou && call.State != domain.DecisionStateInProgress && call.State != domain.DecisionStateDismissed) || ctx.Err() != nil {
			continue
		}
		id := call.Raised.Result.SessionID
		result, ok := seen[id]
		if !ok {
			result.revision, result.repositories, result.err = s.resultSnapshot(ctx, id)
			seen[id] = result
		}
		if errors.Is(result.err, workspacesnapshot.ErrDirty) {
			call.ResultFreshness = "outdated"
			continue
		}
		if result.err == nil && result.revision != "" {
			call.ResultCurrentRepositories = result.repositories
			if result.revision == call.Raised.Result.WorkspaceRevision {
				call.ResultFreshness = "current"
			} else {
				call.ResultFreshness = "outdated"
			}
		}
	}
}
