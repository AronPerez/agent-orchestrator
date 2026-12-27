package controllers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type stoppingConversationService struct {
	fakeConversationService
	by []domain.QueueStop
}

func (s *stoppingConversationService) note(ctx context.Context) error {
	s.by = append(s.by, ports.QueueStopFromContext(ctx))
	return nil
}

func (s *stoppingConversationService) Interrupt(ctx context.Context, _ domain.SessionID) error {
	return s.note(ctx)
}

func (s *stoppingConversationService) InterruptTurn(ctx context.Context, _ domain.SessionID, _ string) error {
	return s.note(ctx)
}

func (s *stoppingConversationService) StopTurn(ctx context.Context, _ domain.SessionID, _ string) error {
	return s.note(ctx)
}

// Only a Stop that a person pressed makes worker reports wait for them.
func TestAStopIsThePersonsUnlessAnAgentAsksForIt(t *testing.T) {
	for kind, want := range map[string]domain.QueueStop{
		access.CallerUser:    domain.QueueStoppedByPerson,
		access.CallerDevice:  domain.QueueStoppedByPerson,
		access.CallerSession: domain.QueueStoppedBySession,
		access.CallerToken:   domain.QueueStoppedBySession,
	} {
		svc := &stoppingConversationService{}
		router := chi.NewRouter()
		(&controllers.ConversationsController{Svc: svc}).Register(router)
		for _, call := range [][2]string{{"conversation/interrupt", ""}, {"conversation/interrupt", `{"turnId":"t"}`}, {"stop-turn", ""}} {
			request := httptest.NewRequest(http.MethodPost, "/sessions/p1-1/"+call[0], strings.NewReader(call[1]))
			router.ServeHTTP(httptest.NewRecorder(), request.WithContext(access.WithCaller(request.Context(), access.Caller{Kind: kind})))
		}
		if len(svc.by) != 3 || svc.by[0] != want || svc.by[1] != want || svc.by[2] != want {
			t.Errorf("%s: stopped by %v, want %v each time", kind, svc.by, want)
		}
	}
}
