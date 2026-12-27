package httpd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// stoppedChat notes who each stop that reaches a chat counts as.
type stoppedChat struct {
	controllers.ConversationService
	by []domain.QueueStop
}

func (s *stoppedChat) Interrupt(ctx context.Context, _ domain.SessionID) error {
	s.by = append(s.by, ports.QueueStopFromContext(ctx))
	return nil
}

func (s *stoppedChat) InterruptTurn(ctx context.Context, id domain.SessionID, _ string) error {
	return s.Interrupt(ctx, id)
}

func (s *stoppedChat) StopTurn(ctx context.Context, id domain.SessionID, _ string) error {
	return s.Interrupt(ctx, id)
}

// Only a Stop that a person pressed makes worker reports wait for them. An
// agent token cannot use the older interrupt route at all.
func TestAStopIsThePersonsUnlessAnAgentAsksForIt(t *testing.T) {
	f := newGateFixture(t)
	chat := &stoppedChat{}
	f.router.Route("/api/v1", func(r chi.Router) { (&controllers.ConversationsController{Svc: chat}).Register(r) })
	token := f.token("agent", access.LevelOperate)
	person := []domain.QueueStop{domain.QueueStoppedByPerson, domain.QueueStoppedByPerson, domain.QueueStoppedByPerson}
	session := []domain.QueueStop{domain.QueueStoppedBySession, domain.QueueStoppedBySession, domain.QueueStoppedBySession}
	for name, tc := range map[string]struct {
		from      func(*http.Request) *http.Request
		interrupt int
		want      []domain.QueueStop
	}{
		"the app, or a command in a plain terminal": {func(r *http.Request) *http.Request { return r }, http.StatusNoContent, person},
		"a paired phone": {func(r *http.Request) *http.Request {
			ctx := requestscope.WithLAN(r.Context())
			return r.WithContext(requestscope.WithCredential(ctx, requestscope.Credential{Kind: requestscope.CredentialDevice, DeviceID: "phone"}))
		}, http.StatusNoContent, person},
		"a command in a session": {func(r *http.Request) *http.Request {
			r.Header.Set(caller.Header, "api-1")
			return r
		}, http.StatusNoContent, session},
		"an agent token": {func(r *http.Request) *http.Request {
			r.Header.Set("Authorization", "Bearer "+token)
			return r
		}, http.StatusForbidden, session[:1]},
	} {
		chat.by = nil
		for _, call := range []struct {
			route, body string
			code        int
		}{
			{"conversation/interrupt", "", tc.interrupt},
			{"conversation/interrupt", `{"turnId":"t"}`, tc.interrupt},
			{"stop-turn", "", http.StatusNoContent},
		} {
			w := httptest.NewRecorder()
			f.router.ServeHTTP(w, tc.from(httptest.NewRequest(http.MethodPost, "/api/v1/sessions/web-1/"+call.route, strings.NewReader(call.body))))
			if w.Code != call.code {
				t.Errorf("%s: %s = %d, want %d: %s", name, call.route, w.Code, call.code, w.Body)
			}
		}
		if !slices.Equal(chat.by, tc.want) {
			t.Errorf("%s: stopped by %v, want %v", name, chat.by, tc.want)
		}
	}
}
