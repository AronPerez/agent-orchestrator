package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
)

const a2uiToolName = "a2ui_render"

// The a2ui_render tool is offered only while the A2UI chat surfaces beta was
// on as a Claude Code or Codex chat started; the session manager then sets
// config.EnvA2UIChat on this server to the guide's path. The daemon checks the
// beta again on every publish, so turning it off stops new surfaces at once.

// a2uiGuide returns the A2UI guide's path when this server offers a2ui_render.
// A side chat's server is a clone of its main chat's, with its own synthetic
// session id that the publish route cannot attach a surface to, so side chats
// do not get the tool.
func a2uiGuide() (string, bool) {
	guide := strings.TrimSpace(os.Getenv(config.EnvA2UIChat))
	if guide == "" || os.Getenv("AO_SIDE_CONVERSATION_ID") != "" {
		return "", false
	}
	if guide == legacyA2UIMarker {
		guide = installedA2UIGuide()
	}
	return guide, true
}

// legacyA2UIMarker is what chats started before the guide path moved here
// carry; their saved server configuration keeps it across daemon upgrades.
const legacyA2UIMarker = "1"

// installedA2UIGuide is the guide in this daemon's data directory.
func installedA2UIGuide() string {
	cfg, err := config.Load()
	if err != nil || cfg.DataDir == "" {
		return "the A2UI guide, skills/using-ao/commands/a2ui.md in Orchestrator's data directory"
	}
	return filepath.ToSlash(filepath.Join(cfg.DataDir, "skills", "using-ao", "commands", "a2ui.md"))
}

// a2uiRequest mirrors the daemon's PublishA2UIRequest.
type a2uiRequest struct {
	Title    string          `json:"title"`
	Messages json.RawMessage `json:"messages"`
}

// a2uiResponse mirrors the daemon's PublishA2UIResponse.
type a2uiResponse struct {
	ActivityID string            `json:"activityId"`
	SurfaceID  string            `json:"surfaceId"`
	Renamed    map[string]string `json:"renamed"`
	Warnings   []string          `json:"warnings"`
}

// addA2UITool offers a2ui_render when this server was started with the beta on.
func (s *server) addA2UITool() {
	guide, ok := a2uiGuide()
	if !ok {
		return
	}
	s.mcp.AddTool(a2uiTool(guide), func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return s.callA2UIRender(ctx, req.Params.Arguments), nil
	})
}

func (s *server) callA2UIRender(ctx context.Context, raw json.RawMessage) *mcp.CallToolResult {
	var args a2uiRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return mcpToolError(fmt.Errorf("invalid arguments: %w", err))
		}
	}
	messages := bytes.TrimSpace(args.Messages)
	// Some models pass the array as a JSON string; take what it holds.
	if len(messages) > 0 && messages[0] == '"' {
		var text string
		if err := json.Unmarshal(messages, &text); err != nil {
			return mcpToolError(fmt.Errorf("invalid messages: %w", err))
		}
		messages = []byte(strings.TrimSpace(text))
	}
	if len(messages) == 0 || messages[0] != '[' {
		return mcpToolError(errors.New("messages must be a JSON array of A2UI v1.0 messages: createSurface, then updateComponents"))
	}
	sessionID := strings.TrimSpace(os.Getenv("AO_SESSION_ID"))
	if sessionID == "" {
		return mcpToolError(errors.New("ao mcp must run inside an Orchestrator chat session (AO_SESSION_ID is not set)"))
	}
	var resp a2uiResponse
	path := "sessions/" + url.PathEscape(sessionID) + "/a2ui"
	if err := s.daemon.PostJSON(ctx, path, a2uiRequest{Title: args.Title, Messages: messages}, &resp); err != nil {
		return mcpToolError(err)
	}
	return &mcp.CallToolResult{Content: []mcp.Content{mcpText(a2uiShownText(resp))}}
}

// a2uiShownText tells the agent the surface is shown, with the ids it renamed
// and the design notes to heed next time.
func a2uiShownText(resp a2uiResponse) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Shown above your reply (surface %s). Do not describe it; add only what it does not say.", resp.SurfaceID)
	if len(resp.Renamed) > 0 {
		b.WriteString("\nRenamed component ids (use letters, digits and _ next time):")
		for _, from := range slices.Sorted(maps.Keys(resp.Renamed)) {
			fmt.Fprintf(&b, " %s→%s", from, resp.Renamed[from])
		}
	}
	for _, w := range resp.Warnings {
		b.WriteString("\nNote: " + w)
	}
	return b.String()
}

// a2uiTool is the tool definition, naming the guide to read before the first call.
func a2uiTool(guide string) *mcp.Tool {
	return &mcp.Tool{
		Name:  a2uiToolName,
		Title: "Render A2UI surface",
		Description: "Beta. Shows a small native, read-only surface in this chat thread, directly above your final reply: " +
			"a table of peer items (PRs, sessions, checks, artifacts), a status list, or typed links to Orchestrator objects. " +
			"It is drawn with Orchestrator's own components, so it matches the app in both themes. " +
			"Send A2UI v1.0 messages for one surface in Orchestrator's chat catalog: Text, Column, Row, Table, Status and EntityLink. " +
			"Before your first call in this session, read " + guide + ": it lists the catalog and its rules. " +
			"There are no buttons, inputs, functions, URLs or HTML: a surface cannot act, so ask questions in your reply text. " +
			"For charts and mockups use html_render. If the call is refused, fix every listed problem and call again once.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"title": map[string]any{
					"type": "string", "minLength": 1, "maxLength": 200, "description": "Short name for the surface, a few words.",
				},
				"messages": map[string]any{
					"type": "array", "minItems": 1, "items": map[string]any{"type": "object"},
					"description": `A2UI v1.0 messages: {"version":"1.0","createSurface":{"surfaceId":...}}, then {"version":"1.0","updateComponents":{"surfaceId":...,"components":[...]}} with a component whose id is "root".`,
				},
			},
			"required": []string{"title", "messages"},
		},
		Annotations: &mcp.ToolAnnotations{
			Title: "Render A2UI surface", ReadOnlyHint: false, DestructiveHint: boolPtr(false), IdempotentHint: false, OpenWorldHint: boolPtr(false),
		},
	}
}
