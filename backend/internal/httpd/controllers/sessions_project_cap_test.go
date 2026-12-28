package controllers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
	"github.com/aoagents/agent-orchestrator/backend/internal/mobilebridge"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// spawnRecorder records the spawn config the controller hands to the service.
type spawnRecorder struct {
	SessionService
	last ports.SpawnConfig
}

func (s *spawnRecorder) Spawn(_ context.Context, cfg ports.SpawnConfig) (domain.Session, int, int, error) {
	s.last = cfg
	return domain.Session{SessionRecord: domain.SessionRecord{ID: "ao-2", ProjectID: cfg.ProjectID, Kind: cfg.Kind, Harness: cfg.Harness}}, 0, 0, nil
}

func TestCoordinationSpawnErrorNamesSettingForPermissionRefusal(t *testing.T) {
	const (
		detail      = "requested \"bypass-permissions\" exceeds \"auto\" in /private/project"
		settingText = "That project does not allow this permission mode for workers started from another machine. Change it in the project's settings on that machine."
	)
	coordinationKey := &requestscope.Credential{Kind: requestscope.CredentialDevice, Scopes: []string{mobilebridge.DeviceScopeAgentCoordination}}
	for _, tc := range []struct {
		name       string
		credential *requestscope.Credential
		code       string
		want       string
	}{
		{"coordination key, permission refused", coordinationKey, "SPAWN_PERMISSION_EXCEEDS_POLICY", settingText},
		{"coordination key, other code", coordinationKey, "UNSUPPORTED_MODEL", coordinationSpawnFailureMessage},
		{"coordination key, manager refused", coordinationKey, "MANAGER_CLOSED", detail},
		{"full credential, permission refused", &requestscope.Credential{Kind: requestscope.CredentialPassword}, "SPAWN_PERMISSION_EXCEEDS_POLICY", detail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", nil)
			req = req.WithContext(requestscope.WithCredential(req.Context(), *tc.credential))
			recorder := httptest.NewRecorder()

			writeSpawnError(recorder, req, apierr.Invalid(tc.code, detail, nil))

			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want %d", recorder.Code, http.StatusBadRequest)
			}
			var body envelope.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Code != tc.code || body.Message != tc.want {
				t.Fatalf("code = %q message = %q, want %q and %q", body.Code, body.Message, tc.code, tc.want)
			}
		})
	}
}

func TestSpawnSetsProjectCapOnlyForCoordinationKey(t *testing.T) {
	for _, tc := range []struct {
		name       string
		credential *requestscope.Credential
		want       bool
	}{
		{"coordination key", &requestscope.Credential{Kind: requestscope.CredentialDevice, Scopes: []string{mobilebridge.DeviceScopeAgentCoordination}}, true},
		{"full device credential", &requestscope.Credential{Kind: requestscope.CredentialDevice}, false},
		{"password", &requestscope.Credential{Kind: requestscope.CredentialPassword}, false},
		{"loopback", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &spawnRecorder{}
			c := &SessionsController{Svc: svc}
			req := httptest.NewRequest(http.MethodPost, "/api/v1/sessions", strings.NewReader(
				`{"projectId":"ao","kind":"worker","harness":"claude-code","prompt":"fix","approvalMode":"bypass-permissions"}`))
			if tc.credential != nil {
				req = req.WithContext(requestscope.WithCredential(req.Context(), *tc.credential))
			}
			recorder := httptest.NewRecorder()

			c.spawn(recorder, req)

			if recorder.Code != http.StatusCreated {
				t.Fatalf("status = %d, want %d; body=%s", recorder.Code, http.StatusCreated, recorder.Body.String())
			}
			if svc.last.CapApprovalAtProject != tc.want {
				t.Fatalf("CapApprovalAtProject = %v, want %v", svc.last.CapApprovalAtProject, tc.want)
			}
			if svc.last.AgentConfig.Permissions != domain.PermissionModeBypassPermissions {
				t.Fatalf("requested mode = %q, want it passed on as %q", svc.last.AgentConfig.Permissions, domain.PermissionModeBypassPermissions)
			}
		})
	}
}
