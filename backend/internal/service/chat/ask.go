package chat

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/pkg/askuser"
)

const askRequestPrefix = "ao-ask-"

type askingProviderKey struct{}

type askQuestion struct {
	questions []askuser.Question
	review    *reviewOffer
	answered  chan askuser.Response
	waiting   bool
	announced bool
	// settle acts on the user's answer before the question closes; an error keeps it open. Nil for the
	// agent's own questions.
	settle func(ctx context.Context, answers []askuser.Answer) error
}

// AskQuestions shows an agent's ask_user questions in the session's chat and
// waits for the answers.
func (s *Service) AskQuestions(ctx context.Context, id domain.SessionID, questions []askuser.Question) (askuser.Response, error) {
	record, err := s.requireChatSession(ctx, id)
	if err != nil {
		return askuser.Response{}, err
	}
	var review *reviewOffer
	if len(questions) == 1 && questions[0].ReviewPR != "" {
		if review, err = s.offerReview(ctx, record, questions[0]); err != nil {
			return askuser.Response{}, err
		}
		if review == nil {
			return askuser.Response{Status: askuser.StatusNotAsked}, nil
		}
	}
	controller, err := s.Controller(id)
	if err != nil {
		return askuser.Response{}, err
	}
	return controller.askWithReview(ctx, questions, review, askuser.Wait(string(record.Harness)))
}

// AskQuestions draws the questions as a pending question in the chat, the
// same card an agent's own question uses, and waits up to wait for the user.
// A question still open after that stays in the chat, and its answer reaches
// the agent as the user's next message.
func (c *Controller) AskQuestions(ctx context.Context, questions []askuser.Question, wait time.Duration) (askuser.Response, error) {
	return c.askWithReview(ctx, questions, nil, wait)
}

func (c *Controller) askWithReview(ctx context.Context, questions []askuser.Question, review *reviewOffer, wait time.Duration) (askuser.Response, error) {
	questions, err := askuser.Validate(questions)
	if err != nil {
		return askuser.Response{}, err
	}
	question := &askQuestion{questions: questions, review: review, answered: make(chan askuser.Response, 1), waiting: true}
	requestID, joined, err := c.showOrJoinQuestion(ctx, question)
	if err != nil {
		return askuser.Response{}, err
	}
	if joined {
		return askuser.Response{Status: askuser.StatusPending, RequestID: requestID}, nil
	}

	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case response := <-question.answered:
		return response, nil
	case <-timer.C:
	case <-ctx.Done():
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	select {
	case response := <-question.answered:
		return response, nil
	default:
	}
	question.waiting = false
	return askuser.Response{Status: askuser.StatusPending, RequestID: requestID}, nil
}

// CanAnswer reports whether a session's chat can still take an answer to a
// pending request. An ask_user question needs a controller that drew it or took
// it back from an earlier one. A provider's own request is taken
// as answerable: the chat host replays it after a reconnect.
func (s *Service) CanAnswer(session domain.SessionID, requestID string) bool {
	if !strings.HasPrefix(requestID, askRequestPrefix) {
		return true
	}
	controller, err := s.Controller(session)
	if err != nil {
		return false
	}
	controller.mu.Lock()
	defer controller.mu.Unlock()
	return controller.askQuestions[requestID] != nil
}

// showOrJoinQuestion draws question in the chat, or adds its review offer to the review question already open there.
func (c *Controller) showOrJoinQuestion(ctx context.Context, question *askQuestion) (requestID string, joined bool, err error) {
	if question.review != nil {
		c.reviewAskMu.Lock()
		defer c.reviewAskMu.Unlock()
		open, err := c.joinReviewQuestion(ctx, question.questions[0], question.review)
		if err != nil || open != "" {
			return open, open != "", err
		}
	} else if from := caller.From(ctx); from == "" || from == string(c.sessionID) {
		review := slices.ContainsFunc(question.questions, func(q askuser.Question) bool { return q.ReviewPR != "" || q.ReviewAsked })
		if provider := c.askingProvider(); !review && provider != "" {
			ctx = context.WithValue(ctx, askingProviderKey{}, provider)
		}
	}
	requestID, err = c.showQuestion(ctx, askRequestPrefix, question)
	return requestID, false, err
}

// A restored controller can be busy without having seen the root turn start.
func (c *Controller) askingProvider() string {
	if !c.mu.TryLock() {
		return ""
	}
	defer c.mu.Unlock()
	if c.reviewID != "" || c.state != ports.ChatControllerBusy || c.observedRoot != c.pendingTurnID || c.ackedTurnID != c.pendingTurnID ||
		c.dispatchingTurnID != "" || c.handoff != controllerHandoffNone || c.compactionPending || c.interrupts != 0 ||
		c.stopCleanups != 0 || c.daemonStoppedTurn != "" || c.pauseDrainForSwitch || c.endpointRefreshInFlight || c.suppressStoppedActivity {
		return ""
	}
	return c.pendingTurnID
}

// Only the display hint belongs to the turn. The question must outlive it.
func (c *Controller) askingTurn(ctx context.Context) string {
	provider, _ := ctx.Value(askingProviderKey{}).(string)
	if provider == "" || c.askingProvider() != provider {
		return ""
	}
	conv, err := c.store.ConversationForSession(ctx, c.sessionID)
	if err != nil || conv.ID != c.conversation.ID || conv.SessionID != c.sessionID || conv.ReviewID != "" ||
		conv.ActiveBranchID == "" || conv.ActiveBranchID != c.conversation.ActiveBranchID {
		return ""
	}
	running, err := c.store.ListVisibleRunningTurnProviderIDs(ctx, conv.ID)
	if err != nil || len(running) != 1 || running[0] != provider {
		return ""
	}
	turn, err := c.store.TurnByProviderID(ctx, conv.ID, provider)
	if err != nil || turn.ID == "" || turn.ProviderTurnID != provider || turn.ConversationID != conv.ID || turn.BranchID != conv.ActiveBranchID ||
		turn.HandledBySessionID != c.sessionID || turn.HandledByReviewID != "" || turn.DeliveredWithTurnID != "" || turn.RolledBackAt != nil ||
		turn.State != domain.TurnStateRunning || turn.StartedAt == nil || turn.CompletedAt != nil || turn.ProviderDeliveryState != domain.ProviderDeliveryAccepted {
		return ""
	}
	start, ok, err := c.store.TurnStart(ctx, conv.ID, provider)
	if err != nil || !ok || start.TurnID != turn.ID || !start.UserSent() || c.askingProvider() != provider {
		return ""
	}
	return turn.ID
}

// AskReport asks the user, in a worker's chat, what its blocked report says. The answer is the worker's next message.
func (s *Service) AskReport(ctx context.Context, id domain.SessionID, reportID, text string) error {
	if _, err := s.requireChatSession(ctx, id); err != nil {
		return err
	}
	controller, err := s.Controller(id)
	if err != nil {
		return err
	}
	return controller.showAskQuestion(ctx, domain.ReportQuestionPrefix+reportID, &askQuestion{questions: []askuser.Question{{Question: text}}, announced: true})
}

func (c *Controller) showAskQuestion(ctx context.Context, requestID string, question *askQuestion) error {
	c.mu.Lock()
	if c.state == ports.ChatControllerStopped {
		c.mu.Unlock()
		return errors.New("the chat is not running")
	}
	if c.askQuestions == nil {
		c.askQuestions = map[string]*askQuestion{}
	}
	c.askQuestions[requestID] = question
	c.mu.Unlock()

	event := ports.ChatEvent{
		Kind: ports.ChatEventInputRequested, ProviderEventID: requestID, RequestID: requestID, ProviderItemID: requestID,
		ActivityKind: domain.ActivityKindUserInput, ActivityStatus: domain.ActivityStatusPending,
		Input: reviewInput(question.questions, question.review),
	}
	projected, _, err := c.projectEvent(ctx, event)
	if err != nil || !projected {
		c.mu.Lock()
		delete(c.askQuestions, requestID)
		c.mu.Unlock()
		return errors.Errorf("show question: %w", cmp.Or(err, errors.New("the chat did not take it")))
	}
	c.afterProject(ctx, event, false)
	return nil
}

// showQuestion draws question as a pending question in the chat and returns its request id.
func (c *Controller) showQuestion(ctx context.Context, idPrefix string, question *askQuestion) (string, error) {
	questions, err := askuser.Validate(question.questions)
	if err != nil {
		return "", err
	}
	question.questions = questions
	requestID := idPrefix + c.newID()
	return requestID, c.showAskQuestion(ctx, requestID, question)
}

// resolveAskQuestion answers an ask_user question. A call still waiting gets
// the answer as its result; otherwise an accepted answer is returned as a
// ChatInputAnswerMessage for the caller to send as the user's next message.
func (c *Controller) resolveAskQuestion(ctx context.Context, requestID string, response ports.ChatInputResponse) (bool, error) {
	c.reviewAskMu.Lock()
	c.mu.Lock()
	question := c.askQuestions[requestID]
	fromAgent := question != nil && question.review != nil && (caller.From(ctx) != "" || access.CallerFrom(ctx).Kind == access.CallerToken)
	changed := question != nil && response.Action == ports.ChatInputActionAccept && question.review.hasUnseenPR(response.Content)
	if !changed && !fromAgent {
		delete(c.askQuestions, requestID)
	}
	c.mu.Unlock()
	c.reviewAskMu.Unlock()
	if question == nil {
		return false, nil
	}
	if fromAgent {
		return true, ErrReviewQuestionUserOnly
	}
	if changed {
		return true, ErrReviewQuestionChanged
	}
	result := askuser.Response{Status: askuser.StatusSkipped, RequestID: requestID}
	if response.Action == ports.ChatInputActionAccept {
		answers := askuser.Answers(question.questions, response.Content)
		if anyAnswerGiven(answers) {
			result = askuser.Response{Status: askuser.StatusAnswered, RequestID: requestID, Answers: answers}
		}
	}
	reopen := func() {
		c.mu.Lock()
		c.askQuestions[requestID] = question
		c.mu.Unlock()
	}
	if question.settle != nil && result.Status == askuser.StatusAnswered {
		if err := question.settle(ctx, result.Answers); err != nil {
			reopen()
			return true, err
		}
	}
	detail, _ := json.Marshal(map[string]any{"action": response.Action, "content": response.Content})
	if err := c.store.ResolveApproval(ctx, c.conversation.ID, requestID, string(detail), c.now()); err != nil {
		reopen()
		return true, errors.Errorf("record input %s: %w", requestID, err)
	}
	c.mu.Lock()
	waiting := question.waiting
	if waiting {
		question.answered <- result
	}
	c.mu.Unlock()
	asMessage := !waiting && result.Status == askuser.StatusAnswered
	if !asMessage || c.busy() {
		c.reportInteractionResolved(ctx, "chat.input.resolved", c.now())
	}
	if asMessage {
		return true, &ports.ChatInputAnswerMessage{Text: askuser.MessageText(result.Answers)}
	}
	return true, nil
}

func anyAnswerGiven(answers []askuser.Answer) bool {
	for _, answer := range answers {
		if len(answer.Answers) > 0 {
			return true
		}
	}
	return false
}

// closeAskQuestions closes the open ask_user questions when the user sends a
// message of their own instead of answering. A call still waiting is told the
// user skipped. Any message settles a question about a blocked report.
func (c *Controller) closeAskQuestions(ctx context.Context, msg ports.ChatUserMessage) {
	if strings.HasPrefix(msg.ClientMessageID, ports.ChatInputAnswerPrefix) {
		return
	}
	fromUser := domain.UserSentMessage(normalizeOrigin(msg.Origin), msg.SenderSessionID, msg.AuthoredByUser)
	c.mu.Lock()
	closed := make([]string, 0, len(c.askQuestions))
	for requestID, question := range c.askQuestions {
		if !fromUser && !strings.HasPrefix(requestID, domain.ReportQuestionPrefix) {
			continue
		}
		closed = append(closed, requestID)
		delete(c.askQuestions, requestID)
		if question.waiting {
			question.answered <- askuser.Response{Status: askuser.StatusSkipped, RequestID: requestID}
		}
	}
	c.mu.Unlock()
	for _, requestID := range closed {
		c.recordQuestionClosed(ctx, requestID)
	}
	// Outside a running turn, the message's own turn reports the activity.
	if len(closed) > 0 && c.busy() {
		c.reportInteractionResolved(ctx, "chat.input.resolved", c.now())
	}
}

func (c *Controller) recordQuestionClosed(ctx context.Context, requestID string) {
	detail, _ := json.Marshal(map[string]any{"action": ports.ChatInputActionCancel})
	if err := c.store.ResolveApproval(ctx, c.conversation.ID, requestID, string(detail), c.now()); err != nil {
		c.log.Debug("close unanswered question failed", "session", c.sessionID, "request", requestID, "error", err)
	}
}

// restoreAskQuestions takes back the questions an earlier controller left open.
// The call that asked is gone, so an answer goes out as the user's next
// message. Call after restoreLiveTurnOwnership and before c.start. A live agent
// kept running, so the user may already have been told of the question.
func (c *Controller) restoreAskQuestions(ctx context.Context, rows ConversationRows, live bool) {
	c.mu.Lock()
	// With no turn running, the end of the one that asked told the user of it.
	announced := live && c.state != ports.ChatControllerBusy
	c.mu.Unlock()
	// A project's chat goes on under a new orchestrator, which starts after this.
	contextStart := int64(0)
	for _, activity := range rows.Activities {
		if strings.HasPrefix(activity.ProviderItemID, domain.ConversationContextResetProviderItemID("")) {
			contextStart = max(contextStart, activity.Sequence)
		}
	}
	for _, activity := range rows.Activities {
		if activity.Status != domain.ActivityStatusPending || !strings.HasPrefix(activity.RequestID, askRequestPrefix) {
			continue
		}
		if activity.Sequence < contextStart {
			// The agent that asked is gone, so its question has expired.
			activity.Status = domain.ActivityStatusFailed
			if err := c.store.UpsertActivity(ctx, c.conversation.ID, "", activity, c.now()); err != nil {
				c.log.Warn("expire a replaced agent's question failed", "session", c.sessionID, "request", activity.RequestID, "error", err)
			}
			continue
		}
		if questionOvertaken(activity, rows) {
			c.recordQuestionClosed(ctx, activity.RequestID)
			continue
		}
		var detail struct {
			Schema json.RawMessage `json:"schema"`
		}
		_ = json.Unmarshal(activity.Detail, &detail)
		questions := askuser.FormQuestions(detail.Schema)
		if len(questions) == 0 {
			c.log.Warn("open question cannot be read back", "session", c.sessionID, "request", activity.RequestID)
			continue
		}
		var schema struct {
			Meta map[string]json.RawMessage `json:"_meta"`
		}
		var review *reviewOffer
		if json.Unmarshal(detail.Schema, &schema) == nil && schema.Meta[domain.ReviewQuestionMetaKey] != nil {
			_ = json.Unmarshal(schema.Meta[domain.ReviewQuestionMetaKey], &review)
		}
		c.mu.Lock()
		if c.askQuestions == nil {
			c.askQuestions = map[string]*askQuestion{}
		}
		c.askQuestions[activity.RequestID] = &askQuestion{questions: questions, review: review, announced: announced}
		c.mu.Unlock()
	}
}

// questionOvertaken reports a question left open though the user has since sent
// a message of their own, which closes one, or the turn that asked was retried.
func questionOvertaken(question domain.ConversationActivity, rows ConversationRows) bool {
	// Without the turns still queued: their messages close the question when sent.
	started := map[string]bool{}
	var askedIn domain.ConversationTurn
	for _, turn := range rows.Turns {
		if turn.StartedAt == nil {
			continue
		}
		started[turn.ID] = true
		if !turn.StartedAt.After(question.CreatedAt) && (askedIn.StartedAt == nil || !turn.StartedAt.Before(*askedIn.StartedAt)) {
			askedIn = turn
		}
	}
	retried := askedIn.ID != "" && slices.ContainsFunc(rows.Turns, func(turn domain.ConversationTurn) bool {
		return turn.RetryOfTurnID == askedIn.ID
	})
	return retried || slices.ContainsFunc(rows.Messages, func(msg domain.ConversationMessage) bool {
		return msg.Role == domain.MessageRoleUser && msg.Sequence > question.Sequence && started[msg.TurnID] &&
			domain.UserSentMessage(msg.Origin, msg.SenderSessionID, msg.AuthoredByUser) &&
			!strings.HasPrefix(msg.ClientMessageID, ports.ChatInputAnswerPrefix)
	})
}

// AsksBetweenTurns reports a chat whose turn ended with a question the user has not answered.
func (s *Service) AsksBetweenTurns(id domain.SessionID) bool {
	c, err := s.Controller(id)
	if err != nil || c.busy() {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.askQuestions) > 0
}

// settleAskQuestionsAtTurnEnd stops routing answers to the ended turn's calls
// and reports whether a question is still open that the user was not told of.
func (c *Controller) settleAskQuestionsAtTurnEnd() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	unannounced := false
	for _, question := range c.askQuestions {
		question.waiting = false
		if !question.announced {
			question.announced = true
			unannounced = true
		}
	}
	return unannounced
}
