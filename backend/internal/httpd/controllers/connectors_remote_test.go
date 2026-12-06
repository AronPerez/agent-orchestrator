package controllers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/connectors"
)

const keyedAddress = "https://actions.example.com/mcp/Xk3pQ9aLmN2vB7cD4eF8gH1j/sse?api_key=s3cretvalue"

// startRecorder tells which way a sign-in was started.
type startRecorder struct {
	ConnectorService
	started []string
}

func (s *startRecorder) Get(context.Context, string) (connectors.Connector, error) {
	return connectors.Connector{
		Key: "zap", Name: "zap", Transport: connectors.TransportHTTP, URL: keyedAddress, Auth: connectors.AuthOAuth,
		Status: connectors.StatusNeedsSignIn, StatusStep: "sign-in", StatusError: "the server refused: Xk3pQ9aLmN2vB7cD4eF8gH1j",
	}, nil
}

func (s *startRecorder) CallbackURL() string { return "http://127.0.0.1:3001/oauth/mcp/callback" }

func (s *startRecorder) StartSignIn(context.Context, string) (string, error) {
	s.started = append(s.started, "local")
	return "https://auth.example.com/authorize?state=s", nil
}

func (s *startRecorder) StartSignInRemote(context.Context, string) (string, error) {
	s.started = append(s.started, "remote")
	return "https://auth.example.com/authorize?state=s", nil
}

func TestAConnectorSignInForAnotherMachineIsStartedTheCarefulWay(t *testing.T) {
	svc := &startRecorder{}
	router := chi.NewRouter()
	router.Route("/api/v1", (&ConnectorsController{Svc: svc}).Register)
	for name, lan := range map[string]bool{"local": false, "remote": true} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/connectors/zap/connect", http.NoBody)
		if lan {
			req = req.WithContext(requestscope.WithLAN(req.Context()))
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if lan && (strings.Contains(body, "Xk3pQ9aLmN2vB7cD4eF8gH1j") || strings.Contains(body, "s3cretvalue")) {
			t.Fatalf("the sign-in response for another machine holds a key: %s", body)
		}
		if !lan && !strings.Contains(body, "Xk3pQ9aLmN2vB7cD4eF8gH1j") {
			t.Fatalf("this machine's own status error lost its text: %s", body)
		}
	}
	slices.Sort(svc.started)
	if !slices.Equal(svc.started, []string{"local", "remote"}) {
		t.Fatalf("sign-ins started as %v, want one local and one remote", svc.started)
	}
}
