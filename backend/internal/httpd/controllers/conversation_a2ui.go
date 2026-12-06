package controllers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/aoagents/agent-orchestrator/backend/internal/a2ui"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apispec"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/envelope"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
)

const (
	publishA2UIPath = "/api/v1/sessions/{sessionId}/a2ui"
	// maxA2UIBody bounds a publish before it is decoded: the surface limit
	// plus room for the title and the request's own JSON.
	maxA2UIBody = a2ui.MaxPayloadBytes + 8<<10
)

var _ a2uiPublisher = (*chatsvc.Service)(nil)

type a2uiPublisher interface {
	PublishA2UI(context.Context, domain.SessionID, chatsvc.A2UIInput) (chatsvc.A2UIResult, error)
}

func (c *ConversationsController) publishA2UI(w http.ResponseWriter, r *http.Request) {
	svc, ok := c.Svc.(a2uiPublisher)
	if !ok {
		apispec.NotImplemented(w, r, "POST", publishA2UIPath)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxA2UIBody))
	if tooLarge := (*http.MaxBytesError)(nil); errors.As(err, &tooLarge) {
		envelope.WriteAPIError(w, r, http.StatusRequestEntityTooLarge, "validation", "A2UI_INVALID",
			fmt.Sprintf("the surface is over %d KiB; send fewer rows or components", a2ui.MaxPayloadBytes>>10), nil)
		return
	}
	var req PublishA2UIRequest
	if err != nil || json.Unmarshal(body, &req) != nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "INVALID_BODY", "request body is not valid JSON", nil)
		return
	}
	messages, err := json.Marshal(req.Messages)
	if err != nil || req.Messages == nil {
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "A2UI_INVALID", "messages must be an array of A2UI v1.0 messages", nil)
		return
	}
	result, err := svc.PublishA2UI(r.Context(), sessionID(r), chatsvc.A2UIInput{Title: req.Title, Messages: messages})
	switch {
	case err == nil:
		envelope.WriteJSON(w, http.StatusCreated, PublishA2UIResponse{
			ActivityID: result.ActivityID, SurfaceID: result.SurfaceID, Renamed: result.Renamed, Warnings: result.Warnings,
		})
	case errors.Is(err, chatsvc.ErrA2UIInvalid):
		envelope.WriteAPIError(w, r, http.StatusBadRequest, "validation", "A2UI_INVALID", err.Error(), nil)
	case errors.Is(err, chatsvc.ErrA2UIDisabled):
		envelope.WriteAPIError(w, r, http.StatusConflict, "conflict", "A2UI_DISABLED", err.Error(), nil)
	case errors.Is(err, chatsvc.ErrA2UIHarness):
		envelope.WriteAPIError(w, r, http.StatusConflict, "conflict", "A2UI_UNSUPPORTED_AGENT", err.Error(), nil)
	case errors.Is(err, chatsvc.ErrNoActiveTurn):
		envelope.WriteAPIError(w, r, http.StatusConflict, "conflict", "A2UI_NO_ACTIVE_TURN",
			"a surface is shown in the turn the agent is running, and no turn is in flight", nil)
	case errors.Is(err, chatsvc.ErrNotChatMode):
		envelope.WriteAPIError(w, r, http.StatusConflict, "conflict", "SESSION_MODE_MISMATCH", "A2UI surfaces work only in chat sessions", nil)
	default:
		writeConversationError(w, r, err)
	}
}
