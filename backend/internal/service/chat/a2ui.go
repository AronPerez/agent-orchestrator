package chat

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/a2ui"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const maxA2UITitleRunes = 200

// ErrA2UIInvalid reports a surface the agent must fix before publishing. The
// wrapped message lists every problem.
var ErrA2UIInvalid = errors.New("invalid A2UI surface")

// ErrA2UIDisabled reports that the A2UI chat surfaces beta is off.
var ErrA2UIDisabled = errors.New("A2UI chat surfaces are off; the user can turn the beta on in Settings > Advanced")

// ErrA2UIHarness reports an agent the pilot is not offered to.
var ErrA2UIHarness = errors.New("A2UI chat surfaces are available to Claude Code and Codex sessions only")

// A2UIInput is a surface an agent shows in its thread: A2UI v1.0 messages for
// Orchestrator's read-only chat catalog.
type A2UIInput struct {
	Title    string
	Messages json.RawMessage
}

// A2UIResult names the timeline row that shows the surface. Renamed lists the
// component ids that were made identifiers, and Warnings the design notes the
// agent should heed next time.
type A2UIResult struct {
	ActivityID string
	SurfaceID  string
	Renamed    map[string]string
	Warnings   []string
}

// A2UIDetail is the stored detail of an "a2ui" system activity. The desktop
// app renders Messages with the same catalog the daemon checked them against.
type A2UIDetail struct {
	Event string       `json:"event"`
	A2UI  A2UIActivity `json:"a2ui"`
}

// A2UIActivity is one published surface.
type A2UIActivity struct {
	Title     string            `json:"title"`
	SurfaceID string            `json:"surfaceId"`
	CatalogID string            `json:"catalogId"`
	Messages  []json.RawMessage `json:"messages"`
}

// PublishA2UI checks an agent's A2UI surface against the read-only chat
// catalog and shows it in the turn the agent is running, above its reply.
// The beta setting is read on every publish, so turning it off stops new
// surfaces even in chats that started with the tool.
func (s *Service) PublishA2UI(ctx context.Context, id domain.SessionID, in A2UIInput) (A2UIResult, error) {
	if s.a2uiChat == nil || !s.a2uiChat(ctx) {
		return A2UIResult{}, ErrA2UIDisabled
	}
	title := strings.TrimSpace(in.Title)
	if n := len([]rune(title)); n == 0 || n > maxA2UITitleRunes {
		return A2UIResult{}, errors.Errorf("%w: the title must be 1-%d characters", ErrA2UIInvalid, maxA2UITitleRunes)
	}
	record, err := s.requireChatSession(ctx, id)
	if err != nil {
		return A2UIResult{}, err
	}
	if !a2ui.Harness(record.Harness) {
		return A2UIResult{}, ErrA2UIHarness
	}
	surface, err := a2ui.Validate(in.Messages)
	if err != nil {
		var invalid *a2ui.InvalidError
		if errors.As(err, &invalid) {
			return A2UIResult{}, errors.Errorf("%w: %s", ErrA2UIInvalid, invalid.Error())
		}
		return A2UIResult{}, err
	}
	controller, err := s.Controller(id)
	if err != nil {
		return A2UIResult{}, err
	}
	detail, err := json.Marshal(A2UIDetail{Event: "a2ui", A2UI: A2UIActivity{
		Title: title, SurfaceID: surface.SurfaceID, CatalogID: a2ui.CatalogID, Messages: surface.Messages,
	}})
	if err != nil {
		return A2UIResult{}, errors.Errorf("encode a2ui detail: %w", err)
	}
	activityID, err := controller.recordA2UI(ctx, title, detail)
	if err != nil {
		return A2UIResult{}, err
	}
	return A2UIResult{ActivityID: activityID, SurfaceID: surface.SurfaceID, Renamed: surface.Renamed, Warnings: surface.Warnings}, nil
}

// recordA2UI attaches a surface to the turn in flight as a system activity
// identified by its "a2ui" discriminator, the way a render is.
func (c *Controller) recordA2UI(ctx context.Context, title string, detail []byte) (string, error) {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	providerTurnID, ok := c.awaitAcknowledgedTurn(ctx)
	if !ok {
		return "", ErrNoActiveTurn
	}
	activityID := c.newID()
	if err := c.store.UpsertActivity(ctx, c.conversation.ID, providerTurnID, domain.ConversationActivity{
		ID:             activityID,
		Kind:           domain.ActivityKindSystem,
		Status:         domain.ActivityStatusCompleted,
		Summary:        title,
		Detail:         detail,
		ProviderItemID: "a2ui:" + activityID,
	}, c.now()); err != nil {
		return "", errors.Errorf("record a2ui surface on turn %s: %w", providerTurnID, err)
	}
	return activityID, nil
}
