package controllers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	decisionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/decision"
	"github.com/aoagents/agent-orchestrator/backend/internal/telemetrymeta"
)

const maxDecisionRequestBytes = 64 << 10

// DecisionService is what the decisions routes need.
type DecisionService interface {
	Raise(context.Context, decisionsvc.Actor, decisionsvc.RaiseInput) (domain.DecisionCall, error)
	Get(context.Context, string) (decisionsvc.Detail, error)
	List(context.Context, decisionsvc.Actor, decisionsvc.Scope) ([]domain.DecisionCall, error)
	Board(context.Context) (decisionsvc.Board, error)
	Search(context.Context, decisionsvc.Actor, string, int) ([]domain.DecisionCall, error)
	Answer(context.Context, decisionsvc.Actor, string, decisionsvc.AnswerInput) (domain.DecisionCall, error)
	Dismiss(context.Context, decisionsvc.Actor, string, string) (domain.DecisionCall, error)
	RecordOutcome(context.Context, decisionsvc.Actor, string, decisionsvc.OutcomeInput) (domain.DecisionCall, error)
	Withdraw(context.Context, decisionsvc.Actor, string) (domain.DecisionCall, error)
	Retire(context.Context, decisionsvc.Actor, string, bool) (domain.DecisionCall, error)
	Kinds(context.Context, decisionsvc.Actor, domain.ProjectID) (decisionsvc.Policy, error)
	Observe(context.Context, decisionsvc.Actor, domain.ProjectID) (decisionsvc.ObserveReport, error)
	Decide(context.Context, decisionsvc.Actor, decisionsvc.DecideInput) (domain.DecisionCall, error)
	Overrule(context.Context, decisionsvc.Actor, string, string) (domain.DecisionCall, error)
	CarriedOut(context.Context, decisionsvc.Actor, string) (domain.DecisionCall, error)
}

// DecisionsController owns the /decisions routes.
type DecisionsController struct {
	Svc   DecisionService
	Turns CallerTurns
}

// Register mounts decision call routes on r.
func (c *DecisionsController) Register(r chi.Router) {
	r.Post("/decisions", c.raise)
	r.Get("/decisions", c.list)
	r.Get("/decisions/board", c.board)
	r.Get("/decisions/{id}", c.get)
	r.Post("/decisions/{id}/answer", c.answer)
	r.Post("/decisions/{id}/dismiss", c.dismiss)
	r.Post("/decisions/{id}/outcome", c.outcome)
	r.Post("/decisions/{id}/withdraw", c.withdraw)
	r.Post("/decisions/{id}/retire", c.retire)
	c.registerAutonomy(r)
}

// registerAutonomy mounts the autonomy-levels routes: the project's decision
// kinds and observe readout, and decisions made on the person's behalf.
func (c *DecisionsController) registerAutonomy(r chi.Router) {
	r.Get("/decisions/kinds", c.kinds)
	r.Get("/decisions/observe", c.observe)
	r.Post("/decisions/decided", c.decide)
	r.Post("/decisions/{id}/overrule", c.overrule)
	r.Post("/decisions/{id}/carried-out", c.carriedOut)
}

func (c *DecisionsController) raise(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/decisions")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxDecisionRequestBytes)
	var req RaiseDecisionRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	options := make([]domain.DecisionOption, len(req.Options))
	for i, option := range req.Options {
		options[i] = domain.DecisionOption{Label: option.Label, Consequence: option.Consequence, Recommended: option.Recommended}
	}
	links := make([]domain.DecisionLink, len(req.Links))
	for i, link := range req.Links {
		links[i] = domain.DecisionLink{Label: link.Label, URL: link.URL}
	}
	input := decisionsvc.RaiseInput{
		Title: req.Title, Context: req.Context, Options: options, Links: links, Reference: req.Reference, ResultReportID: req.ResultReportID,
		Urgency: req.Urgency, Kind: req.Kind, RecommendWhy: req.RecommendWhy, Choose: req.Choose,
	}
	if req.Prediction != nil {
		input.Prediction = &domain.DecisionPrediction{Option: req.Prediction.Option, Why: req.Prediction.Why, Undo: req.Prediction.Undo}
	}
	actor := decisionActor(r)
	if c.Turns != nil && strings.TrimSpace(req.Reference) == domain.GoalStaffingDecisionReference {
		input.OriginTurnID = c.Turns.TeamRequestTurnID(r.Context(), actor.Session)
	}
	call, err := c.Svc.Raise(r.Context(), actor, input)
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "DECISION_RAISE_FAILED", "Unable to raise decision")
		return
	}
	envelope.WriteJSON(w, http.StatusCreated, decisionCallResponse(call))
}

func (c *DecisionsController) list(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/decisions")
		return
	}
	actor := decisionActor(r)
	values := r.URL.Query()
	query := strings.TrimSpace(values.Get("q"))
	_, hasQuery := values["q"]
	if raw, byTurn := values["originTurnId"]; byTurn {
		c.listStaffing(w, r, commaList(raw))
		return
	}
	var (
		calls []domain.DecisionCall
		err   error
	)
	if rawIDs, hasIDs := values["ids"]; hasIDs {
		lookup, ok := c.Svc.(interface {
			Lookup(context.Context, []string) ([]domain.DecisionCall, error)
		})
		if !ok {
			apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/decisions?ids=")
			return
		}
		calls, err = lookup.Lookup(r.Context(), commaList(rawIDs))
	} else if hasQuery {
		limit, ok := decisionSearchLimit(values)
		if !ok {
			envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "DECISION_LIMIT_INVALID",
				"limit must be a whole number of at least 1", nil)
			return
		}
		calls, err = c.Svc.Search(r.Context(), actor, query, limit)
	} else {
		scope := decisionsvc.Scope(r.URL.Query().Get("scope"))
		if scope == "" {
			scope = decisionsvc.ScopeNeedsYou
		}
		calls, err = c.Svc.List(r.Context(), actor, scope)
	}
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "DECISION_LIST_FAILED", "Unable to list decisions")
		return
	}
	response := ListDecisionsResponse{Calls: make([]DecisionCallResponse, len(calls))}
	for i := range calls {
		response.Calls[i] = decisionCallResponse(calls[i])
	}
	envelope.WriteJSON(w, http.StatusOK, response)
}

func commaList(values []string) []string {
	var out []string
	for _, raw := range values {
		for _, value := range strings.Split(raw, ",") {
			if value = strings.TrimSpace(value); value != "" {
				out = append(out, value)
			}
		}
	}
	return out
}

func (c *DecisionsController) listStaffing(w http.ResponseWriter, r *http.Request, turnIDs []string) {
	ledger, ok := c.Svc.(interface {
		StaffingCalls(context.Context, []string, []string) ([]domain.StaffingCall, error)
	})
	if !ok {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/decisions?originTurnId=")
		return
	}
	calls, err := ledger.StaffingCalls(r.Context(), turnIDs, nil)
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "DECISION_LIST_FAILED", "Unable to list decisions")
		return
	}
	response := ListDecisionsResponse{Calls: make([]DecisionCallResponse, len(calls))}
	for i := range calls {
		response.Calls[i] = decisionCallResponse(calls[i].Call)
		response.Calls[i].DeliveredAnswerEntryIDs = calls[i].DeliveredEntryIDs
	}
	envelope.WriteJSON(w, http.StatusOK, response)
}

// decisionSearchLimit reads an optional page size for q. Absent means the
// service default; values above the maximum are capped rather than refused.
func decisionSearchLimit(values map[string][]string) (int, bool) {
	raw, present := values["limit"]
	if !present {
		return 0, true
	}
	limit, err := strconv.Atoi(strings.TrimSpace(raw[0]))
	if err != nil || limit < 1 {
		return 0, false
	}
	return min(limit, decisionsvc.MaxDecisionSearchLimit), true
}

func (c *DecisionsController) board(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/decisions/board")
		return
	}
	board, err := c.Svc.Board(r.Context())
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "DECISION_BOARD_FAILED", "Unable to load decisions")
		return
	}
	response := DecisionBoardResponse{
		Calls:         make([]DecisionCallResponse, len(board.Calls)),
		NeedsYouCount: board.NeedsYouCount,
		ServingHostID: board.ServingHostID,
		DoneSince:     board.DoneSince,
	}
	for i := range board.Calls {
		response.Calls[i] = decisionCallResponse(board.Calls[i])
	}
	envelope.WriteJSON(w, http.StatusOK, response)
}

func (c *DecisionsController) kinds(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/decisions/kinds")
		return
	}
	project := domain.ProjectID(strings.TrimSpace(r.URL.Query().Get("project")))
	policy, err := c.Svc.Kinds(r.Context(), decisionActor(r), project)
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "DECISION_KINDS_FAILED", "Unable to list decision kinds")
		return
	}
	response := DecisionKindsResponse{
		ProjectID: string(policy.ProjectID), Mode: string(policy.Mode), SupportsExplicitReserved: true,
		Kinds: make([]DecisionKindResponse, len(policy.Kinds)),
	}
	for i, kind := range policy.Kinds {
		response.Kinds[i] = DecisionKindResponse{ID: string(kind.ID), Label: kind.Label, Reserved: kind.Reserved, ReservedByDefault: kind.ReservedByDefault}
	}
	envelope.WriteJSON(w, http.StatusOK, response)
}

func (c *DecisionsController) observe(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/decisions/observe")
		return
	}
	project := domain.ProjectID(strings.TrimSpace(r.URL.Query().Get("project")))
	report, err := c.Svc.Observe(r.Context(), decisionActor(r), project)
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "DECISION_OBSERVE_FAILED", "Unable to report observe mode")
		return
	}
	response := DecisionObserveResponse{
		ProjectID: string(report.ProjectID), Mode: string(report.Mode),
		Rows: make([]DecisionObserveRowResponse, len(report.Rows)),
	}
	for i, row := range report.Rows {
		response.Rows[i] = DecisionObserveRowResponse{
			Kind: string(row.Kind), Label: row.Label, Reserved: row.Reserved,
			Calls: row.Calls, Answered: row.Answered, Agreed: row.Agreed, Differed: row.Differed,
		}
	}
	envelope.WriteJSON(w, http.StatusOK, response)
}

func (c *DecisionsController) get(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodGet, "/api/v1/decisions/{id}")
		return
	}
	detail, err := c.Svc.Get(r.Context(), chi.URLParam(r, "id"))
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "DECISION_GET_FAILED", "Unable to get decision")
		return
	}
	response := DecisionDetailResponse{
		Call:    decisionCallResponse(detail.Call),
		History: make([]DecisionEntryResponse, 0, len(detail.Entries)),
	}
	for _, entry := range detail.Entries {
		if entry.Kind != domain.DecisionKindStreamChanged {
			response.History = append(response.History, decisionEntryResponse(entry))
		}
	}
	envelope.WriteJSON(w, http.StatusOK, response)
}

func (c *DecisionsController) decide(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/decisions/decided")
		return
	}
	var req DecideRequest
	if !decodeDecisionRequest(w, r, &req, false) {
		return
	}
	links := make([]domain.DecisionLink, len(req.Links))
	for i, link := range req.Links {
		links[i] = domain.DecisionLink{Label: link.Label, URL: link.URL}
	}
	call, err := c.Svc.Decide(r.Context(), decisionActor(r), decisionsvc.DecideInput{
		Key: req.Key, Kind: req.Kind, What: req.What, Why: req.Why, Undo: req.Undo, Verify: req.Verify, Links: links, Reference: req.Reference,
	})
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "DECISION_DECIDE_FAILED", "Unable to record decision")
		return
	}
	envelope.WriteJSON(w, http.StatusCreated, decisionCallResponse(call))
}

func (c *DecisionsController) overrule(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/decisions/{id}/overrule")
		return
	}
	var req OverruleDecisionRequest
	if !decodeDecisionRequest(w, r, &req, false) {
		return
	}
	call, err := c.Svc.Overrule(r.Context(), decisionActor(r), chi.URLParam(r, "id"), req.Note)
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "DECISION_OVERRULE_FAILED", "Unable to overrule decision")
		return
	}
	envelope.WriteJSON(w, http.StatusOK, decisionCallResponse(call))
}

func (c *DecisionsController) carriedOut(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/decisions/{id}/carried-out")
		return
	}
	call, err := c.Svc.CarriedOut(r.Context(), decisionActor(r), chi.URLParam(r, "id"))
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "DECISION_CARRIED_OUT_FAILED", "Unable to confirm the decision was carried out")
		return
	}
	envelope.WriteJSON(w, http.StatusOK, decisionCallResponse(call))
}

func (c *DecisionsController) answer(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/decisions/{id}/answer")
		return
	}
	var req AnswerDecisionRequest
	if !decodeDecisionRequest(w, r, &req, false) {
		return
	}
	call, err := c.Svc.Answer(r.Context(), decisionActor(r), chi.URLParam(r, "id"), decisionsvc.AnswerInput{
		Choice: req.Choice, Option: req.Option, Options: req.Options, Note: req.Note, OnlyWhileNeedsYou: req.OnlyWhileNeedsYou, SeenResultRevision: req.SeenResultRevision,
		// A header, not a body field: daemons that predate it ignore an unknown
		// header but would reject an unknown body field.
		IdempotencyKey: strings.TrimSpace(r.Header.Get("Idempotency-Key")),
	})
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "DECISION_ANSWER_FAILED", "Unable to answer decision")
		return
	}
	envelope.WriteJSON(w, http.StatusOK, decisionCallResponse(call))
}

func (c *DecisionsController) dismiss(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/decisions/{id}/dismiss")
		return
	}
	var req DismissDecisionRequest
	if !decodeDecisionRequest(w, r, &req, true) {
		return
	}
	call, err := c.Svc.Dismiss(r.Context(), decisionActor(r), chi.URLParam(r, "id"), req.Note)
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "DECISION_DISMISS_FAILED", "Unable to dismiss decision")
		return
	}
	envelope.WriteJSON(w, http.StatusOK, decisionCallResponse(call))
}

func (c *DecisionsController) outcome(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/decisions/{id}/outcome")
		return
	}
	var req DecisionOutcomeRequest
	if !decodeDecisionRequest(w, r, &req, false) {
		return
	}
	call, err := c.Svc.RecordOutcome(r.Context(), decisionActor(r), chi.URLParam(r, "id"), decisionsvc.OutcomeInput{
		ForEntry: req.ForEntry, Text: req.Text, Link: req.Link,
	})
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "DECISION_OUTCOME_FAILED", "Unable to record decision outcome")
		return
	}
	envelope.WriteJSON(w, http.StatusOK, decisionCallResponse(call))
}

func (c *DecisionsController) withdraw(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/decisions/{id}/withdraw")
		return
	}
	call, err := c.Svc.Withdraw(r.Context(), decisionActor(r), chi.URLParam(r, "id"))
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "DECISION_WITHDRAW_FAILED", "Unable to withdraw decision")
		return
	}
	envelope.WriteJSON(w, http.StatusOK, decisionCallResponse(call))
}

func (c *DecisionsController) retire(w http.ResponseWriter, r *http.Request) {
	if c.Svc == nil {
		apispec.NotImplemented(w, r, http.MethodPost, "/api/v1/decisions/{id}/retire")
		return
	}
	var req RetireDecisionRequest
	if !decodeDecisionRequest(w, r, &req, false) {
		return
	}
	call, err := c.Svc.Retire(r.Context(), decisionActor(r), chi.URLParam(r, "id"), req.Retired)
	if err != nil {
		envelope.WriteErrorWithCode(w, r, err, "DECISION_RETIRE_FAILED", "Unable to retire decision")
		return
	}
	envelope.WriteJSON(w, http.StatusOK, decisionCallResponse(call))
}

func decodeDecisionRequest(w http.ResponseWriter, r *http.Request, dst any, optional bool) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxDecisionRequestBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		if optional && errors.Is(err, io.EOF) {
			return true
		}
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return false
	}
	return true
}

func decisionActor(r *http.Request) decisionsvc.Actor {
	if session := caller.From(r.Context()); session != "" {
		return decisionsvc.Actor{Session: domain.SessionID(session)}
	}
	surface, _ := telemetrymeta.SurfaceFromContext(r.Context())
	return decisionsvc.Actor{Surface: surface}
}

func decisionCallResponse(call domain.DecisionCall) DecisionCallResponse {
	options := make([]DecisionOptionPayload, len(call.Raised.Options))
	for i, option := range call.Raised.Options {
		options[i] = DecisionOptionPayload{Label: option.Label, Consequence: option.Consequence, Recommended: option.Recommended}
	}
	links := make([]DecisionLinkPayload, len(call.Raised.Links))
	for i, link := range call.Raised.Links {
		links[i] = DecisionLinkPayload{Label: link.Label, URL: link.URL}
	}
	response := DecisionCallResponse{
		ID: call.ID, Link: domain.DecisionCallURL(call.ID), State: string(call.State), StateLabel: call.State.Label(),
		Title: call.Raised.Title, Context: call.Raised.Context, Options: options, RecommendWhy: call.Raised.RecommendWhy,
		Links: links, Reference: call.Raised.Reference, OriginTurnID: call.Raised.OriginTurnID,
		ProjectID: string(call.Raised.ProjectID), ProjectName: call.Raised.ProjectName,
		StreamSessionID: string(call.Raised.StreamSessionID), StreamName: call.Raised.StreamName,
		HostID: call.Origin, MachineLabel: call.Raised.MachineLabel,
		OwnerSessionID: string(call.Raised.OwnerSessionID), OwnerSessionName: call.Raised.OwnerSessionName,
		RaisedAt: call.RaisedAt, Choice: call.Choice, Option: call.Option, ChosenOptions: call.ChosenOptions, ChosenLabel: call.ChosenLabel(), Note: call.Note,
		AnswerSurface: string(call.AnswerSurface), StandingEntryID: call.StandingEntryID, AnswerKeyDigest: call.AnswerKeyDigest,
		Outcome: call.Outcome, OutcomeLink: call.OutcomeLink, OutcomeReason: call.OutcomeReason,
		Retired: call.Retired, Delivery: string(call.Delivery), DeliveredTo: string(call.DeliveredTo),
		DeliveredToName: call.DeliveredToName, DeliveredFallback: call.DeliveredFallback,
		ChangedAfterClose: call.ChangedAfterClose,
		Urgency:           call.Raised.EffectiveUrgency(), Kind: string(call.Raised.Kind),
		Reserved: call.Raised.Reserved, AutonomyMode: string(call.Raised.AutonomyMode),
	}
	if result := call.Raised.Result; result != nil {
		if call.State == domain.DecisionStateNeedsYou && call.Delivery == domain.DecisionDeliveryOutdated && (call.ResultOutdatedReason == "changed" || call.ResultOutdatedReason == "not_seen") {
			response.ResultOutdatedReason = call.ResultOutdatedReason
		}
		freshness := call.ResultFreshness
		if freshness == "" {
			freshness = "unknown"
		}
		response.Result = &DecisionResultResponse{SessionID: string(result.SessionID), SessionName: result.SessionName, ReportID: result.ReportID, WorkspaceRevision: result.WorkspaceRevision, Evidence: result.Evidence, VerificationState: string(result.VerificationState), Freshness: freshness, Repositories: result.Repositories, CurrentRepositories: call.ResultCurrentRepositories}
	}
	if kind, ok := domain.LookupDecisionKind(string(call.Raised.Kind)); ok {
		response.KindLabel = kind.Label
	}
	if call.TakesSeveral() {
		response.Choose = domain.DecisionChooseSeveral
	}
	if prediction := call.Raised.Prediction; prediction != nil {
		response.Prediction = &DecisionPredictionPayload{Option: prediction.Option, Why: prediction.Why, Undo: prediction.Undo}
		if prediction.Option >= 1 && prediction.Option <= len(call.Raised.Options) {
			response.Prediction.Label = call.Raised.Options[prediction.Option-1].Label
		}
	}
	if agreed, known := call.PredictionAgreed(); known {
		response.PredictionAgreed = &agreed
	}
	if call.Decided != nil {
		response.Decided = &DecisionDecidedResponse{Key: call.Decided.Key, Undo: call.Decided.Undo, Verify: call.Decided.Verify, OutsidePolicy: call.Decided.OutsidePolicy, CarriedOut: call.Decided.CarriedOut}
		if !call.Decided.CarriedOutAt.IsZero() {
			carriedOutAt := call.Decided.CarriedOutAt
			response.Decided.CarriedOutAt = &carriedOutAt
		}
	}
	if !call.AnsweredAt.IsZero() {
		answeredAt := call.AnsweredAt
		response.AnsweredAt = &answeredAt
	}
	if !call.OutcomeAt.IsZero() {
		outcomeAt := call.OutcomeAt
		response.OutcomeAt = &outcomeAt
	}
	return response
}

func decisionEntryResponse(entry domain.DecisionEntry) DecisionEntryResponse {
	response := DecisionEntryResponse{
		ID: entry.ID, Kind: string(entry.Kind), WrittenAt: entry.WrittenAt, HostID: entry.Origin,
		AuthorKind: string(entry.AuthorKind), AuthorSurface: string(entry.AuthorSurface), AuthorSession: string(entry.AuthorSession),
	}
	switch entry.Kind {
	case domain.DecisionKindAnswered:
		var payload domain.DecisionAnsweredPayload
		if json.Unmarshal(entry.Payload, &payload) == nil {
			response.Choice, response.Option, response.Note = payload.Choice, payload.Option, payload.Note
			response.Options = payload.Options
			response.AnswerKeyDigest = payload.KeyDigest()
		}
	case domain.DecisionKindDecided:
		var payload domain.DecisionDecidedPayload
		if json.Unmarshal(entry.Payload, &payload) == nil {
			response.Text = payload.What
		}
	case domain.DecisionKindCarriedOut:
		var payload domain.DecisionCarriedOutPayload
		if json.Unmarshal(entry.Payload, &payload) == nil {
			response.ForEntry = payload.ForEntry
		}
	case domain.DecisionKindOverruled:
		var payload domain.DecisionOverruledPayload
		if json.Unmarshal(entry.Payload, &payload) == nil {
			response.Note = payload.Note
		}
	case domain.DecisionKindDismissed:
		var payload domain.DecisionDismissedPayload
		if json.Unmarshal(entry.Payload, &payload) == nil {
			response.Note = payload.Note
		}
	case domain.DecisionKindDelivered:
		var payload domain.DecisionDeliveredPayload
		if json.Unmarshal(entry.Payload, &payload) == nil {
			response.ForEntry = payload.ForEntry
			response.Status, response.SessionID = payload.Status, string(payload.SessionID)
			response.SessionName, response.Fallback = payload.SessionName, payload.Fallback
		}
	case domain.DecisionKindOutcome:
		var payload domain.DecisionOutcomePayload
		if json.Unmarshal(entry.Payload, &payload) == nil {
			response.ForEntry = payload.ForEntry
			response.Text, response.Link = payload.Text, payload.Link
			if payload.Reason == domain.DecisionOutcomeSessionEnded {
				response.Reason = payload.Reason
			}
		}
	case domain.DecisionKindRetired:
		var payload domain.DecisionRetiredPayload
		if json.Unmarshal(entry.Payload, &payload) == nil {
			response.Retired = &payload.Retired
		}
	}
	return response
}
