package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
)

const a2uiMessages = `[{"version":"1.0","createSurface":{"surfaceId":"prs"}},{"version":"1.0","updateComponents":{"surfaceId":"prs","components":[{"id":"root","component":"Text","text":"hi"}]}}]`

func a2uiServer(t *testing.T, status int, respBody string) (*httptest.Server, *previewCapture) {
	t.Helper()
	capture := &previewCapture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		capture.called, capture.body, capture.path, capture.method = true, string(body), r.URL.Path, r.Method
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, respBody)
	}))
	t.Cleanup(srv.Close)
	return srv, capture
}

func toolNames(t *testing.T) []string {
	t.Helper()
	var names []string
	for _, tool := range runMCP(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)[0].Result.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// a2uiListed is the a2ui_render entry of tools/list; the tool is not last.
func a2uiListed(t *testing.T) mcpListedTool {
	t.Helper()
	for _, tool := range runMCP(t, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)[0].Result.Tools {
		if tool.Name == "a2ui_render" {
			return tool
		}
	}
	t.Fatal("a2ui_render is not listed")
	return mcpListedTool{}
}

func TestA2UIToolOfferedWhenGuideConfigured(t *testing.T) {
	t.Setenv(config.EnvA2UIChat, "")
	if names := toolNames(t); strings.Contains(strings.Join(names, ","), "a2ui_render") {
		t.Fatalf("a2ui_render offered without guide config: %v", names)
	}
	reply := runMCP(t, mcpCall("a2ui_render", map[string]any{"title": "x", "messages": json.RawMessage(a2uiMessages)}))[0]
	if reply.Error == nil || !strings.Contains(reply.Error.Message, "unknown tool") {
		t.Fatalf("call without guide config = %+v", reply)
	}

	t.Setenv(config.EnvA2UIChat, "/ao/skills/using-ao/commands/a2ui.md")
	t.Setenv("AO_SIDE_CONVERSATION_ID", "")
	last := a2uiListed(t)
	if last.Name != "a2ui_render" || strings.Join(last.InputSchema.Required, ",") != "title,messages" {
		t.Fatalf("a2ui_render tool = %+v", last)
	}
	if !strings.Contains(last.Description, "read /ao/skills/using-ao/commands/a2ui.md") {
		t.Fatalf("description does not name the guide: %q", last.Description)
	}
	if strings.Contains(strings.ToLower(last.Description), "beta") {
		t.Fatalf("description still calls A2UI beta: %q", last.Description)
	}

	// A chat started before the guide path moved here carries "1"; it is
	// pointed at the installed guide, not told to read "1".
	setConfigEnv(t)
	t.Setenv(config.EnvA2UIChat, "1")
	if d := a2uiListed(t).Description; !strings.Contains(d, "/skills/using-ao/commands/a2ui.md") || strings.Contains(d, "read 1:") {
		t.Fatalf("legacy marker description: %q", d)
	}

	// A side chat's server is a clone of its main chat's with its own session
	// id; the daemon attaches what it publishes to the side's own turn.
	t.Setenv(config.EnvA2UIChat, "/ao/skills/using-ao/commands/a2ui.md")
	t.Setenv("AO_SIDE_CONVERSATION_ID", "side-1")
	if names := toolNames(t); !strings.Contains(strings.Join(names, ","), "a2ui_render") {
		t.Fatalf("side chat not offered a2ui_render: %v", names)
	}
}

func TestA2UIRenderPublishes(t *testing.T) {
	t.Setenv("AO_SIDE_CONVERSATION_ID", "")
	t.Setenv(config.EnvA2UIChat, "/ao/skills/using-ao/commands/a2ui.md")
	t.Setenv("AO_SESSION_ID", "aa-47")
	cfg := setConfigEnv(t)
	srv, capture := a2uiServer(t, http.StatusCreated,
		`{"activityId":"a1","surfaceId":"prs","renamed":{"pr-row":"pr_row"},"warnings":["2 headings; use at most one per surface"]}`)
	writeRunFileFor(t, cfg, srv)

	for name, messages := range map[string]any{
		"array":  json.RawMessage(a2uiMessages),
		"string": a2uiMessages,
	} {
		t.Run(name, func(t *testing.T) {
			reply := runMCP(t, mcpCall("a2ui_render", map[string]any{"title": "Open PRs", "messages": messages}))[0]
			if reply.Result.IsError || capture.path != "/api/v1/sessions/aa-47/a2ui" || capture.method != http.MethodPost {
				t.Fatalf("result = %+v, hit %s %s", reply.Result, capture.method, capture.path)
			}
			var sent struct {
				Title    string
				Messages []map[string]any
			}
			if err := json.Unmarshal([]byte(capture.body), &sent); err != nil || sent.Title != "Open PRs" || len(sent.Messages) != 2 {
				t.Fatalf("sent %s (%v)", capture.body, err)
			}
			text := reply.Result.Content[0].Text
			for _, want := range []string{"Shown above your reply (surface prs)", "pr-row→pr_row", "Note: 2 headings"} {
				if !strings.Contains(text, want) {
					t.Errorf("result text %q lacks %q", text, want)
				}
			}
		})
	}
}

func TestA2UIRenderRefusals(t *testing.T) {
	t.Setenv("AO_SIDE_CONVERSATION_ID", "")
	t.Setenv(config.EnvA2UIChat, "/ao/skills/using-ao/commands/a2ui.md")
	t.Setenv("AO_SESSION_ID", "aa-47")
	cfg := setConfigEnv(t)
	srv, capture := a2uiServer(t, http.StatusBadRequest,
		`{"code":"A2UI_INVALID","message":"invalid A2UI surface: component \"go\" is a Button: this pilot is read-only"}`)
	writeRunFileFor(t, cfg, srv)

	reply := runMCP(t, mcpCall("a2ui_render", map[string]any{"title": "x", "messages": map[string]any{"version": "1.0"}}))[0]
	if !reply.Result.IsError || capture.called {
		t.Fatalf("an object instead of an array reached the daemon: %+v", reply.Result)
	}
	reply = runMCP(t, mcpCall("a2ui_render", map[string]any{"title": "x", "messages": json.RawMessage(a2uiMessages)}))[0]
	if !reply.Result.IsError || !strings.Contains(reply.Result.Content[0].Text, "read-only") {
		t.Fatalf("daemon refusal not passed to the agent: %+v", reply.Result)
	}
}

func TestA2UIRenderUsesSessionConfigWithoutEnv(t *testing.T) {
	t.Setenv(config.EnvA2UIChat, "")
	t.Setenv("AO_SESSION_ID", "")
	srv, capture := a2uiServer(t, http.StatusCreated, `{"activityId":"a2","surfaceId":"prs"}`)
	cfg := SessionConfig{SessionID: "aa-99", A2UIGuide: "/ao/skills/using-ao/commands/a2ui.md"}
	s := newServer(NewLoopbackDaemonClient(srv.URL, srv.Client(), srv.Client(), cfg), cfg, "test")

	ctx := context.Background()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	if _, err := s.mcp.Connect(ctx, serverTransport, nil); err != nil {
		t.Fatal(err)
	}
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()

	res, err := client.CallTool(ctx, &mcp.CallToolParams{
		Name:      "a2ui_render",
		Arguments: map[string]any{"title": "Open PRs", "messages": json.RawMessage(a2uiMessages)},
	})
	if err != nil || res.IsError {
		t.Fatalf("CallTool: %v %+v", err, res)
	}
	if capture.path != "/api/v1/sessions/aa-99/a2ui" || capture.method != http.MethodPost {
		t.Fatalf("hit %s %s, want POST /api/v1/sessions/aa-99/a2ui", capture.method, capture.path)
	}
}
