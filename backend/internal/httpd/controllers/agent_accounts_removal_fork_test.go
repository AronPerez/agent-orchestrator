package controllers_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type refusedRemoval struct {
	controllers.AgentAccountService
	err error
}

func (s refusedRemoval) Remove(context.Context, string) error { return s.err }

// "Stop that agent" helps nobody whose session reads stopped already.
func TestARefusedAccountRemovalSaysWhatToDo(t *testing.T) {
	for advice, err := range map[string]error{
		"Stop that agent, then remove the account again.":       ports.ErrAgentAccountInUse,
		"Restart this computer, then remove the account again.": errors.Join(ports.ErrAgentAccountInUse, ports.ErrAgentAccountStopUnproven),
	} {
		r := chi.NewRouter()
		(&controllers.AgentAccountsController{Svc: refusedRemoval{err: err}}).Register(r)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/agents/accounts/acct-a", nil))
		if body := rec.Body.String(); rec.Code != http.StatusConflict || !strings.Contains(body, `"AGENT_ACCOUNT_IN_USE"`) || !strings.Contains(body, advice) {
			t.Fatalf("status %d body %s, want %q", rec.Code, body, advice)
		}
	}
}
