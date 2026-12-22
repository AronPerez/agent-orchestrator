package daemon

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

func TestSessionLegacyInterruptStillRefusesTUI(t *testing.T) {
	for _, legacy := range []bool{true, false} {
		sessions := &fakeSessionLifecycle{}
		svc := sessionConversationService{
			Service:  chatsvc.New(chatsvc.Options{Sessions: reportDeliveryStore{rec: domain.SessionRecord{ID: "ao-1", Mode: domain.SessionModeTUI}}}),
			sessions: sessions,
		}
		router := chi.NewRouter()
		controller := controllers.ConversationsController{Svc: svc}
		controller.Register(router)
		path := "/sessions/ao-1/stop-turn"
		if legacy {
			path = "/sessions/ao-1/conversation/interrupt"
		}
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, path, nil))
		if legacy {
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "SESSION_MODE_MISMATCH") || sessions.interrupted != "" {
				t.Fatalf("legacy interrupt: status=%d body=%s terminal=%q", response.Code, response.Body, sessions.interrupted)
			}
		} else if response.Code != http.StatusNoContent || sessions.interrupted != "ao-1" {
			t.Fatalf("stop turn: status=%d terminal=%q", response.Code, sessions.interrupted)
		}
	}
}

// AO-327: the side panel names the terminal turn it meant to stop. A Stop that
// arrives after a new turn started stops nothing and says the turn changed.
func TestStopTurnPassesTurnAndReportsChangedTurn(t *testing.T) {
	sessions := &fakeSessionLifecycle{interruptErr: sessionmanager.ErrTurnChanged}
	svc := sessionConversationService{
		Service:  chatsvc.New(chatsvc.Options{Sessions: reportDeliveryStore{rec: domain.SessionRecord{ID: "ao-1", Mode: domain.SessionModeTUI}}}),
		sessions: sessions,
	}
	router := chi.NewRouter()
	controller := controllers.ConversationsController{Svc: svc}
	controller.Register(router)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/sessions/ao-1/stop-turn", strings.NewReader(`{"turnId":"turn-a"}`)))
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "SESSION_TURN_CHANGED") || sessions.stopTurnID != "turn-a" {
		t.Fatalf("status=%d body=%s turn=%q", response.Code, response.Body, sessions.stopTurnID)
	}
}
