package controllers

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
	"github.com/aoagents/agent-orchestrator/backend/internal/mobilebridge"
)

func TestCoordinationSpawnErrorPreservesOriginalDiagnostic(t *testing.T) {
	const privateDiagnostic = "/private/project/worktrees/other-session"
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{
			name:   "setup conflict",
			err:    apierr.Conflict("WORKSPACE_PROVISION_FAILED", "setup failed at "+privateDiagnostic, nil),
			status: http.StatusConflict,
			code:   "WORKSPACE_PROVISION_FAILED",
		},
		{
			name:   "spawn internal failure",
			err:    apierr.InternalCause("SPAWN_CREATE_FAILED", "create failed at "+privateDiagnostic, errors.New("private cause")),
			status: http.StatusInternalServerError,
			code:   "SPAWN_CREATE_FAILED",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", nil)
			req = req.WithContext(requestscope.WithCredential(req.Context(), requestscope.Credential{
				Kind: requestscope.CredentialDevice, Scopes: []string{mobilebridge.DeviceScopeAgentCoordination},
			}))
			req, captured := envelope.WithErrorCapture(req)
			recorder := httptest.NewRecorder()

			writeSpawnError(recorder, req, tc.err)

			if recorder.Code != tc.status {
				t.Fatalf("status = %d, want %d", recorder.Code, tc.status)
			}
			var body envelope.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Code != tc.code || body.Message != coordinationSpawnFailureMessage || strings.Contains(recorder.Body.String(), privateDiagnostic) {
				t.Fatalf("response = %+v, body=%s", body, recorder.Body.String())
			}
			if !errors.Is(captured().Err, tc.err) {
				t.Fatalf("captured error = %v, want original %v", captured().Err, tc.err)
			}
		})
	}
}

// A coordination-scoped peer sees that a session's turn failed and why in fixed
// words, but not the provider's own error text, which may carry a private
// diagnostic. The session read model itself keeps the text.
func TestCoordinationSessionViewRedactsTurnFailureError(t *testing.T) {
	const providerText = "upstream https://user:secret@proxy.internal/v1 refused the model"
	sess := domain.Session{SessionRecord: domain.SessionRecord{ID: "ao-1", ProjectID: "p"}}
	sess.LastTurnFailure = &domain.SessionTurnFailure{
		TurnID: "turn-1", Summary: "The model is not available on this account",
		Error: providerText, FailureCode: domain.ConversationFailureModelUnavailable,
	}

	owner := sessionView(httptest.NewRequest(http.MethodGet, "/api/v1/sessions/ao-1", nil), "", sess)
	if owner.LastTurnFailure == nil || owner.LastTurnFailure.Error != providerText {
		t.Fatalf("owner view = %+v, want the provider's text", owner.LastTurnFailure)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/sessions/ao-1", nil)
	req = req.WithContext(requestscope.WithCredential(req.Context(), requestscope.Credential{
		Kind: requestscope.CredentialDevice, Scopes: []string{mobilebridge.DeviceScopeAgentCoordination},
	}))
	peer := sessionView(req, "", sess)
	if peer.LastTurnFailure == nil || peer.LastTurnFailure.Error != "" ||
		peer.LastTurnFailure.Summary != sess.LastTurnFailure.Summary || peer.LastTurnFailure.FailureCode != domain.ConversationFailureModelUnavailable {
		t.Fatalf("peer view = %+v, want the summary and code without the provider's text", peer.LastTurnFailure)
	}
	body, err := json.Marshal(peer)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "secret@") {
		t.Fatalf("peer body leaks the provider's text: %s", body)
	}
	if sess.LastTurnFailure.Error != providerText {
		t.Fatal("redacting the peer view changed the session read model")
	}
}
