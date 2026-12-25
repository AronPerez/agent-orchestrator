package decision

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// Decision cards let a call be answered from the phone app in the App Store,
// which has no decision screen but already answers a chat question card. For
// each call in Needs you raised on this machine, the asking session's chat
// carries one card (see domain.DecisionCardDetail). Answering it records an
// ordinary ledger answer through Service.Answer; the agent never sees the card.
// The card closes when the call leaves Needs you, however that happens.

// CardStore is the persistence the card projector and resolver need.
type CardStore interface {
	ListDecisionCallsByState(context.Context, domain.DecisionCallState, int) ([]domain.DecisionCall, error)
	GetDecisionCall(context.Context, string) (domain.DecisionCall, bool, error)
	GetSession(context.Context, domain.SessionID) (domain.SessionRecord, bool, error)
	ConversationForSession(context.Context, domain.SessionID) (domain.ConversationRecord, error)
	ConversationActivityByRequest(ctx context.Context, conversationID, requestID string) (domain.ConversationActivity, bool, error)
	UpsertActivity(ctx context.Context, conversationID, providerTurnID string, activity domain.ConversationActivity, now time.Time) error
	ListPendingDecisionCards(context.Context) ([]domain.DecisionCardRef, error)
	ResolveApproval(ctx context.Context, conversationID, requestID, detailJSON string, now time.Time) error
}

// CardProjectorDeps configures a CardProjector.
type CardProjectorDeps struct {
	Store CardStore
	// HostID is this machine. Only calls raised here get a card: the asking
	// session lives here, and session ids are per machine.
	HostID     string
	RetryDelay time.Duration
	Log        *slog.Logger
	Now        func() time.Time
	NewID      func() string
}

// CardProjector keeps each waiting call's card in its asking session's chat.
// Like the notification projector it never runs inside a ledger write: an
// append only wakes it, and every pass rescans, so a missed pass is repaired by
// the next one.
type CardProjector struct {
	store      CardStore
	hostID     string
	retryDelay time.Duration
	log        *slog.Logger
	now        func() time.Time
	newID      func() string
	wake       chan struct{}
}

// NewCardProjector constructs an idle projector; call Run to start it.
func NewCardProjector(d CardProjectorDeps) *CardProjector {
	if d.RetryDelay <= 0 {
		d.RetryDelay = 30 * time.Second
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.NewID == nil {
		d.NewID = func() string { return "act_" + uuid.NewString() }
	}
	return &CardProjector{
		store: d.Store, hostID: d.HostID, retryDelay: d.RetryDelay, log: d.Log, now: d.Now, newID: d.NewID,
		wake: make(chan struct{}, 1),
	}
}

// Wake asks for another pass without blocking.
func (p *CardProjector) Wake() {
	if p == nil {
		return
	}
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Run passes once immediately, then after every wake, and retries a failed
// pass after RetryDelay until ctx is cancelled.
func (p *CardProjector) Run(ctx context.Context) {
	for {
		var (
			retry <-chan time.Time
			timer *time.Timer
		)
		if err := p.Reconcile(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			// Ids only: call text never reaches logs.
			p.log.Warn("decision card pass failed", "err", err)
			timer = time.NewTimer(p.retryDelay)
			retry = timer.C
		}
		select {
		case <-ctx.Done():
		case <-p.wake:
		case <-retry:
		}
		if timer != nil {
			timer.Stop()
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// Reconcile shows a card for every waiting local call that has a chat to show
// it in, then closes every card whose call is no longer waiting. One call's
// failure does not stop the others.
func (p *CardProjector) Reconcile(ctx context.Context) error {
	if p.hostID == "" {
		return nil
	}
	var errs []error
	calls, err := p.store.ListDecisionCallsByState(ctx, domain.DecisionStateNeedsYou, -1)
	if err != nil {
		errs = append(errs, err)
	}
	for _, call := range calls {
		if err := p.ensureCard(ctx, call); err != nil {
			errs = append(errs, errors.Errorf("card for %s: %w", call.ID, err))
		}
	}
	cards, err := p.store.ListPendingDecisionCards(ctx)
	if err != nil {
		errs = append(errs, err)
	}
	for _, card := range cards {
		if err := p.closeIfSettled(ctx, card); err != nil {
			errs = append(errs, errors.Errorf("close %s: %w", card.RequestID, err))
		}
	}
	return errors.Join(errs...)
}

// ensureCard writes a call's card once. A card that already exists, open or
// closed, is left alone: no rewrite on every pass, and a card the person
// declined on the phone stays declined.
func (p *CardProjector) ensureCard(ctx context.Context, call domain.DecisionCall) error {
	if !p.waiting(call) || call.Raised.OwnerSessionID == "" {
		return nil
	}
	session, ok, err := p.store.GetSession(ctx, call.Raised.OwnerSessionID)
	if err != nil || !ok {
		return err
	}
	// A terminal-mode session has no chat to show a card in.
	if domain.NormalizeSessionMode(session.Mode) != domain.SessionModeChat {
		return nil
	}
	conversation, err := p.store.ConversationForSession(ctx, session.ID)
	if errors.Is(err, domain.ErrNoConversation) {
		return nil
	}
	if err != nil {
		return err
	}
	request := domain.DecisionCardRequestID(call.ID)
	if _, exists, err := p.store.ConversationActivityByRequest(ctx, conversation.ID, request); err != nil || exists {
		return err
	}
	detail, err := domain.DecisionCardDetail(call)
	if err != nil {
		return err
	}
	return p.store.UpsertActivity(ctx, conversation.ID, "", domain.ConversationActivity{
		ID: p.newID(), Kind: domain.ActivityKindUserInput, Status: domain.ActivityStatusPending,
		Summary: "Decision needed: " + call.Raised.Title, Detail: detail, RequestID: request,
	}, p.now())
}

func (p *CardProjector) closeIfSettled(ctx context.Context, card domain.DecisionCardRef) error {
	callID, ok := domain.DecisionCardCallID(card.RequestID)
	if !ok {
		return nil
	}
	call, found, err := p.store.GetDecisionCall(ctx, callID)
	if err != nil {
		return err
	}
	if found && p.waiting(call) {
		return nil
	}
	return closeCard(ctx, p.store, card.ConversationID, card.RequestID, "ledger", p.now())
}

func (p *CardProjector) waiting(call domain.DecisionCall) bool {
	return call.State == domain.DecisionStateNeedsYou && call.Origin == p.hostID && call.Decided == nil
}

func closeCard(ctx context.Context, store CardStore, conversationID, requestID, by string, now time.Time) error {
	detail, _ := json.Marshal(map[string]string{"resolvedBy": by})
	return store.ResolveApproval(ctx, conversationID, requestID, string(detail), now)
}

// Card actions, as the chat question card sends them.
const (
	CardAccept  = "accept"
	CardDecline = "decline"
	CardCancel  = "cancel"
)

// CardsDeps configures Cards.
type CardsDeps struct {
	Service *Service
	Store   CardStore
	Now     func() time.Time
}

// Cards answers decision cards. It is reached from the chat question route
// for request ids with domain.DecisionCardRequestPrefix, before any agent.
type Cards struct {
	svc   *Service
	store CardStore
	now   func() time.Time
}

// NewCards constructs the card resolver.
func NewCards(d CardsDeps) *Cards {
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Cards{svc: d.Service, store: d.Store, now: d.Now}
}

// Resolve applies one card answer submitted through a session's chat. Accept
// records the ledger answer (the person only, recorded with the request's
// surface; the card's request id is the idempotency key, so a retry of a lost
// response records nothing new). An accept with no answer of this card's own
// (Skip), decline and cancel close the card and write nothing: the call stays
// waiting on the desktop. A card that is not waiting,
// or a call answered elsewhere, reports ports.ErrChatRequestNotPending.
func (c *Cards) Resolve(
	ctx context.Context,
	actor Actor,
	session domain.SessionID,
	requestID, action string,
	content map[string]any,
) error {
	callID, ok := domain.DecisionCardCallID(requestID)
	if !ok {
		return ports.ErrChatRequestNotPending
	}
	// The card lives in the asking session's chat; any other session's URL
	// finds nothing to answer.
	conversation, err := c.store.ConversationForSession(ctx, session)
	if errors.Is(err, domain.ErrNoConversation) {
		return ports.ErrChatRequestNotPending
	}
	if err != nil {
		return err
	}
	card, found, err := c.store.ConversationActivityByRequest(ctx, conversation.ID, requestID)
	if err != nil {
		return err
	}
	if !found || card.Kind != domain.ActivityKindUserInput {
		return ports.ErrChatRequestNotPending
	}
	if card.Status != domain.ActivityStatusPending {
		if action == CardAccept && c.recordedByThisCard(ctx, callID, requestID) {
			return nil
		}
		return ports.ErrChatRequestNotPending
	}
	switch action {
	case CardDecline, CardCancel:
		return closeCard(ctx, c.store, conversation.ID, requestID, action, c.now())
	case CardAccept:
	default:
		return apierr.Invalid("DECISION_CARD_ACTION_INVALID", "A card is answered with accept, decline or cancel.", nil)
	}
	answer, answered, err := domain.DecisionCardAnswer(callID, content, domain.DecisionCardHasCheckboxes(callID, card.Detail))
	if err != nil {
		return invalidDecision(err)
	}
	if !answered {
		// Skip, or a form holding only another card's leftovers: nothing is
		// recorded, and the card closes like a decline.
		return closeCard(ctx, c.store, conversation.ID, requestID, "skipped", c.now())
	}
	var detail struct {
		WorkspaceRevision string `json:"workspaceRevision"`
	}
	if err := json.Unmarshal(card.Detail, &detail); err != nil {
		return err
	}
	_, err = c.svc.Answer(ctx, actor, callID, AnswerInput{
		Choice: answer.Choice, Option: answer.Option, Options: answer.Options, Note: answer.Note,
		IdempotencyKey: requestID, OnlyWhileNeedsYou: true, SeenResultRevision: detail.WorkspaceRevision,
	})
	if isWrongState(err) {
		// Answered, dismissed or withdrawn elsewhere: the card is stale.
		if closeErr := closeCard(ctx, c.store, conversation.ID, requestID, "ledger", c.now()); closeErr != nil {
			return closeErr
		}
		return ports.ErrChatRequestNotPending
	}
	if err != nil {
		return err
	}
	return closeCard(ctx, c.store, conversation.ID, requestID, CardAccept, c.now())
}

// recordedByThisCard reports whether the call's standing answer is the one
// this card recorded: a phone retrying a send whose response it lost.
func (c *Cards) recordedByThisCard(ctx context.Context, callID, requestID string) bool {
	call, found, err := c.store.GetDecisionCall(ctx, callID)
	return err == nil && found && call.AnswerKeyDigest != "" &&
		call.AnswerKeyDigest == domain.DecisionIdempotencyKeyDigest(requestID)
}

func isWrongState(err error) bool {
	var apiErr *apierr.Error
	return errors.As(err, &apiErr) && apiErr.Code == "DECISION_WRONG_STATE"
}
