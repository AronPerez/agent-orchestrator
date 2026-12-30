package chat

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/pkg/askuser"
)

const askRequestPrefix = "ao-ask-"

type askQuestion struct {
	questions []askuser.Question
	answered  chan askuser.Response
	waiting   bool
	announced bool
}

// AskQuestions shows an agent's ask_user questions in the session's chat and
// waits for the answers.
func (s *Service) AskQuestions(ctx context.Context, id domain.SessionID, questions []askuser.Question) (askuser.Response, error) {
	record, err := s.requireChatSession(ctx, id)
	if err != nil {
		return askuser.Response{}, err
	}
	controller, err := s.Controller(id)
	if err != nil {
		return askuser.Response{}, err
	}
	return controller.AskQuestions(ctx, questions, askuser.Wait(string(record.Harness)))
}

// AskQuestions draws the questions as a pending question in the chat, the
// same card an agent's own question uses, and waits up to wait for the user.
// A question still open after that stays in the chat, and its answer reaches
// the agent as the user's next message.
func (c *Controller) AskQuestions(ctx context.Context, questions []askuser.Question, wait time.Duration) (askuser.Response, error) {
	questions, err := askuser.Validate(questions)
	if err != nil {
		return askuser.Response{}, err
	}
	requestID := askRequestPrefix + c.newID()
	message, schema := askuser.Form(questions)
	question := &askQuestion{questions: questions, answered: make(chan askuser.Response, 1), waiting: true}
	c.mu.Lock()
	if c.state == ports.ChatControllerStopped {
		c.mu.Unlock()
		return askuser.Response{}, errors.New("the chat is not running")
	}
	if c.askQuestions == nil {
		c.askQuestions = map[string]*askQuestion{}
	}
	c.askQuestions[requestID] = question
	c.mu.Unlock()

	event := ports.ChatEvent{
		Kind: ports.ChatEventInputRequested, ProviderEventID: requestID, RequestID: requestID, ProviderItemID: requestID,
		ActivityKind: domain.ActivityKindUserInput, ActivityStatus: domain.ActivityStatusPending,
		Input: &ports.ChatInputRequest{Mode: ports.ChatInputModeForm, Message: message, Schema: schema},
	}
	projected, _, err := c.projectEvent(ctx, event)
	if err != nil || !projected {
		c.mu.Lock()
		delete(c.askQuestions, requestID)
		c.mu.Unlock()
		return askuser.Response{}, errors.Errorf("show question: %w", cmp.Or(err, errors.New("the chat did not take it")))
	}
	c.afterProject(ctx, event, false)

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

// resolveAskQuestion answers an ask_user question. A call still waiting gets
// the answer as its result; otherwise an accepted answer is returned as a
// ChatInputAnswerMessage for the caller to send as the user's next message.
func (c *Controller) resolveAskQuestion(ctx context.Context, requestID string, response ports.ChatInputResponse) (bool, error) {
	c.mu.Lock()
	question := c.askQuestions[requestID]
	delete(c.askQuestions, requestID)
	c.mu.Unlock()
	if question == nil {
		return false, nil
	}
	result := askuser.Response{Status: askuser.StatusSkipped, RequestID: requestID}
	if response.Action == ports.ChatInputActionAccept {
		answers := askuser.Answers(question.questions, response.Content)
		if anyAnswerGiven(answers) {
			result = askuser.Response{Status: askuser.StatusAnswered, RequestID: requestID, Answers: answers}
		}
	}
	detail, _ := json.Marshal(map[string]any{"action": response.Action, "content": response.Content})
	if err := c.store.ResolveApproval(ctx, c.conversation.ID, requestID, string(detail), c.now()); err != nil {
		c.mu.Lock()
		c.askQuestions[requestID] = question
		c.mu.Unlock()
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
// user skipped.
func (c *Controller) closeAskQuestions(ctx context.Context, msg ports.ChatUserMessage) {
	if !domain.UserSentMessage(normalizeOrigin(msg.Origin), msg.SenderSessionID, msg.AuthoredByUser) ||
		strings.HasPrefix(msg.ClientMessageID, ports.ChatInputAnswerPrefix) {
		return
	}
	c.mu.Lock()
	closed := make([]string, 0, len(c.askQuestions))
	for requestID, question := range c.askQuestions {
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
		c.mu.Lock()
		if c.askQuestions == nil {
			c.askQuestions = map[string]*askQuestion{}
		}
		c.askQuestions[activity.RequestID] = &askQuestion{questions: questions, announced: announced}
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
