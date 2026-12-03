package controllers_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	decisionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/decision"
)

type fakeDecisionCards struct {
	err       error
	called    bool
	actor     decisionsvc.Actor
	session   domain.SessionID
	requestID string
	action    string
	content   map[string]any
}

func (f *fakeDecisionCards) Resolve(_ context.Context, actor decisionsvc.Actor, session domain.SessionID, requestID, action string, content map[string]any) error {
	f.called, f.actor, f.session, f.requestID, f.action, f.content = true, actor, session, requestID, action, content
	return f.err
}

func decisionCardServer(t *testing.T, service *fakeConversationService, cards controllers.DecisionCardResolver) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(httpd.NewRouterWithControl(config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, httpd.APIDeps{
		Sessions: newFakeSessionService(), Conversations: service, DecisionCards: cards,
	}, httpd.ControlDeps{}))
	t.Cleanup(server.Close)
	return server
}

const cardPath = "/api/v1/sessions/p1-1/conversation/inputs/ao-decision%3Adec_1/resolve"

// A decision card is answered by the ledger, never by the agent: the route
// hands it to the card resolver before the conversation service.
func TestDecisionCardAnswersGoToTheLedgerNotTheAgent(t *testing.T) {
	service := &fakeConversationService{}
	cards := &fakeDecisionCards{}
	server := decisionCardServer(t, service, cards)
	postConversationJSON(t, server, cardPath, `{"action":"accept","content":{"question_0":"2"}}`, http.StatusNoContent)
	if !cards.called || cards.session != "p1-1" || cards.requestID != "ao-decision:dec_1" ||
		cards.action != "accept" || cards.content["question_0"] != "2" {
		t.Fatalf("card resolve = %+v", cards)
	}
	// A loopback request without a session caller is the person.
	if cards.actor.Session != "" {
		t.Fatalf("actor = %+v", cards.actor)
	}
	if service.inputRequestID != "" {
		t.Fatalf("card answer reached the agent: %q", service.inputRequestID)
	}

	// Every other request id still goes to the agent, unchanged.
	postConversationJSON(t, server, "/api/v1/sessions/p1-1/conversation/inputs/acp-request%3Ahost%3A2/resolve",
		`{"action":"decline"}`, http.StatusNoContent)
	if service.inputRequestID != "acp-request:host:2" {
		t.Fatalf("agent request = %q", service.inputRequestID)
	}
}

func TestDecisionCardErrorsMapToTheCardContract(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"already answered elsewhere": {ports.ErrChatRequestNotPending, http.StatusConflict},
		"agent cannot answer":        {apierr.Forbidden("DECISION_PERSON_ONLY", "Only the person can answer."), http.StatusForbidden},
		"invalid answer":             {apierr.Invalid("DECISION_INVALID", "Choose an option.", nil), http.StatusBadRequest},
	} {
		t.Run(name, func(t *testing.T) {
			server := decisionCardServer(t, &fakeConversationService{}, &fakeDecisionCards{err: tc.err})
			postConversationJSON(t, server, cardPath, `{"action":"accept","content":{"question_0":"1"}}`, tc.want)
		})
	}
}

// Without a resolver (an older wiring) a card is never sent to the agent.
func TestDecisionCardWithoutResolverIsNotPending(t *testing.T) {
	service := &fakeConversationService{}
	server := decisionCardServer(t, service, nil)
	postConversationJSON(t, server, cardPath, `{"action":"accept","content":{"question_0":"1"}}`, http.StatusConflict)
	if service.inputRequestID != "" {
		t.Fatalf("card answer reached the agent: %q", service.inputRequestID)
	}
}
