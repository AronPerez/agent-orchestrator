package controllers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
	"github.com/aoagents/agent-orchestrator/backend/internal/mobilebridge"
)

// PushRegistry is the controller-facing push-device registry contract, satisfied
// by *mobilebridge.DeviceRegistry.
type PushRegistry interface {
	Upsert(dev mobilebridge.PushDevice) error
	UnregisterToken(token string) error
	Unpair(id string) error
}

// RequestDeviceRevoker is the request-cancelable bridge path used by phone
// self-unpair. It is narrower than the desktop device-management surface.
type RequestDeviceRevoker interface {
	RevokeDeviceFromRequest(context.Context, string) (installID string, found bool, err error)
}

// PushController owns the /push/devices routes: a paired phone registers (and
// unregisters) its Expo push token so the daemon's dispatcher can reach it. The
// routes live on the REST surface behind the shared Bearer auth, so only a phone
// holding the connection password can register.
type PushController struct {
	Registry PushRegistry
	// Devices links a push registration to the device token that made it.
	Devices *mobilebridge.AccessDevices
	// Access routes self-unpair through the bridge's synchronized descendant
	// revocation. Nil keeps focused registry-only tests compatible.
	Access RequestDeviceRevoker
	// Now stamps CreatedAt/LastSeenAt; overridable in tests. Defaults to time.Now.
	Now func() time.Time
}

// Register mounts the push-device routes on the supplied router.
func (c *PushController) Register(r chi.Router) {
	r.Post("/push/devices", c.register)
	r.Delete("/push/devices/{token}", c.unregister)
	r.Delete("/push/pairings/{id}", c.unpair)
}

func (c *PushController) now() time.Time {
	if c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}

func (c *PushController) register(w http.ResponseWriter, r *http.Request) {
	if c.Registry == nil {
		apispec.NotImplemented(w, r, "POST", "/api/v1/push/devices")
		return
	}
	const maxRegistrationBytes = 4 << 10
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRegistrationBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		envelope.WriteAPIError(w, r, http.StatusRequestEntityTooLarge, "bad_request", "PUSH_BODY_TOO_LARGE", "Push registration body is too large", nil)
		return
	}
	var req RegisterPushDeviceRequest
	if err != nil || json.Unmarshal(body, &req) != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_JSON", "Invalid JSON body", nil)
		return
	}
	// Token is optional: a row represents a paired phone, not a push
	// registration. An empty token means "no notifications yet" (permission not
	// granted, or a build that can't mint one); a non-empty one must still be a
	// well-formed Expo push token.
	if req.Token != "" && !mobilebridge.ValidPushToken(req.Token) {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_PUSH_TOKEN",
			"token must be a well-formed Expo push token", nil)
		return
	}
	// A registration has to identify a phone somehow. Exactly two shapes are
	// valid: a real installId (token optional), or a token from a build too old to
	// send one. With neither there is nothing to key a row on and nothing for a
	// later registration to merge with, so synthesizing an id would mint a
	// permanent row representing no device — and repeating the call would mint
	// another, growing the roster with phantoms.
	if req.InstallID == "" && req.Token == "" {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "MISSING_DEVICE_IDENTITY",
			"installId or token is required", nil)
		return
	}
	if n := req.Notifications; n != nil && (!n.enabledPresent || !validMutedKinds(n.MutedKinds)) {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "INVALID_NOTIFICATIONS",
			"notifications needs enabled true or false, and at most 32 mutedKinds of 1 to 64 characters", nil)
		return
	}
	installID := req.InstallID
	if installID == "" {
		// Phone builds installed before install IDs existed don't send one. Synthesize
		// a legacy id rather than rejecting the registration; Upsert's token-adoption
		// path merges this row into the real one once that phone updates and sends a
		// genuine install ID. Mirrors LoadRegistry's migration of pre-existing rows.
		installID = mobilebridge.LegacyInstallIDPrefix + uuid.NewString()
	}
	now := c.now()
	dev := mobilebridge.PushDevice{
		InstallID:  installID,
		Token:      req.Token,
		Platform:   req.Platform,
		DeviceName: req.DeviceName,
		HostName:   req.HostName,
		OnlyHost:   req.OnlyHost,
		CreatedAt:  now,
		LastSeenAt: now,
	}
	if n := req.Notifications; n != nil {
		dev.Notifications = &mobilebridge.PushNotifications{Off: !n.Enabled, MutedKinds: n.MutedKinds}
	}
	err = c.Registry.Upsert(dev)
	switch {
	case errors.Is(err, mobilebridge.ErrPushFieldTooLong):
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "bad_request", "PUSH_FIELD_TOO_LONG", err.Error(), nil)
		return
	case errors.Is(err, mobilebridge.ErrPushRegistryFull):
		envelope.WriteAPIError(w, r, http.StatusConflict, "conflict", "PUSH_REGISTRY_FULL", err.Error(), nil)
		return
	case err != nil:
		envelope.WriteAPIError(w, r, http.StatusInternalServerError, "internal", "PUSH_REGISTER", err.Error(), nil)
		return
	}
	if credential := requestscope.CredentialFrom(r.Context()); c.Devices != nil && credential.Kind == requestscope.CredentialDevice && req.InstallID != "" {
		// Best effort: the registration stands, and the next one links it.
		_ = c.Devices.LinkInstall(credential.DeviceID, req.InstallID)
	}
	envelope.WriteJSON(w, http.StatusOK, PushDeviceEnvelope{Device: PushDeviceResponse{
		Token:      dev.Token,
		Platform:   dev.Platform,
		DeviceName: dev.DeviceName,
		CreatedAt:  dev.CreatedAt,
		LastSeenAt: dev.LastSeenAt,
	}})
}

func (c *PushController) unregister(w http.ResponseWriter, r *http.Request) {
	if c.Registry == nil {
		apispec.NotImplemented(w, r, "DELETE", "/api/v1/push/devices/{token}")
		return
	}
	// chi decodes the percent-encoded token (the Expo token's [ ] brackets are
	// URL-encoded by the client). Deleting an unknown token is a clean no-op.
	token := chi.URLParam(r, "token")
	if err := c.Registry.UnregisterToken(token); err != nil {
		envelope.WriteAPIError(w, r, http.StatusInternalServerError, "internal", "PUSH_UNREGISTER", err.Error(), nil)
		return
	}
	envelope.WriteJSON(w, http.StatusOK, UnregisterPushDeviceResponse{Token: token, Deleted: true})
}

// unpair handles DELETE /api/v1/push/pairings/{id}: the phone telling this
// daemon it is no longer paired ("Disconnect & forget server", or moving to
// another desktop). Distinct from unregister, which only detaches the push token
// and leaves the phone listed as notifications-off.
func (c *PushController) unpair(w http.ResponseWriter, r *http.Request) {
	if c.Registry == nil {
		apispec.NotImplemented(w, r, "DELETE", "/api/v1/push/pairings/{id}")
		return
	}
	id := chi.URLParam(r, "id")
	// Remove the push row before the bearer. If this durable write fails, the
	// credential remains valid and the phone can retry. If the later revocation
	// fails, Unpair is idempotent, so the still-valid bearer can retry that step
	// without leaving an unreachable push registration behind.
	if err := c.Registry.Unpair(id); err != nil {
		envelope.WriteAPIError(w, r, http.StatusInternalServerError, "internal", "DEVICE_UNPAIR_FAILED",
			"Could not unpair the device", nil)
		return
	}
	if credential := requestscope.CredentialFrom(r.Context()); credential.Kind == requestscope.CredentialDevice {
		var err error
		if c.Access != nil {
			_, _, err = c.Access.RevokeDeviceFromRequest(r.Context(), credential.DeviceID)
		} else if c.Devices != nil {
			_, _, err = c.Devices.Revoke(credential.DeviceID)
		}
		if err != nil {
			envelope.CaptureError(r, err)
			envelope.WriteAPIError(w, r, http.StatusServiceUnavailable, "unavailable", "DEVICE_UNPAIR_RETRY",
				"The device could not be unpaired yet. Retry the request.", nil)
			return
		}
	}
	// RevokeDeviceFromRequest leaves only this response-carrying connection open.
	w.WriteHeader(http.StatusNoContent)
}
