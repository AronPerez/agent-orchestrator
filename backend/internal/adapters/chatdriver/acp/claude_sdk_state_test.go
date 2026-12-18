package acp

import (
	"io"
	"log/slog"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func TestClaudeFreshInventoryHasExplicitAuthority(t *testing.T) {
	for _, method := range []string{claudeMCPServersMethod, claudeSDKMessageMethod} {
		for _, inventory := range []struct {
			json    string
			initial bool
		}{
			{`[]`, true},
			{`[{"name":"tracker","status":"connected"}]`, true},
			{`null`, false},
			{`[{"name":"tracker","status":"unknown"}]`, false},
		} {
			conv := &conversation{log: slog.New(slog.DiscardHandler), sessionID: "native", events: make(chan ports.ChatEvent, 4)}
			params := `{"sessionId":"native","mcp_servers":` + inventory.json + `}`
			if method == claudeSDKMessageMethod {
				params = `{"sessionId":"native","message":{"type":"system","subtype":"init","mcp_servers":` + inventory.json + `}}`
			}
			conv.handleNotification(method, []byte(params))
			initial := false
			select {
			case event := <-conv.events:
				initial = event.MCPServersInitial
			default:
			}
			if initial != inventory.initial {
				t.Errorf("%s %s: initial=%t, want %t", method, inventory.json, initial, inventory.initial)
			}
			if !inventory.initial {
				complete := `{"sessionId":"native","mcp_servers":[]}`
				if method == claudeSDKMessageMethod {
					complete = `{"sessionId":"native","message":{"type":"system","subtype":"init","mcp_servers":[]}}`
				}
				conv.handleNotification(method, []byte(complete))
				select {
				case event := <-conv.events:
					if !event.MCPServersInitial {
						t.Errorf("partial report consumed initial inventory authority: %+v", event)
					}
				default:
					t.Errorf("missing complete inventory after %s", inventory.json)
				}
				conv.handleNotification(method, []byte(complete))
				if len(conv.events) != 0 {
					t.Error("complete inventory was re-announced without a change")
				}
			}
		}
	}
}

func TestClaudeIncompleteInventoryPreservesReportedServers(t *testing.T) {
	conv := &conversation{log: slog.New(slog.DiscardHandler), sessionID: "native", events: make(chan ports.ChatEvent, 8)}
	conv.handleNotification(claudeMCPServersMethod, []byte(`{"sessionId":"native","mcp_servers":[{"name":"saved","status":"connected"}]}`))
	<-conv.events
	for _, params := range []string{
		`{"sessionId":"native"}`,
		`{"sessionId":"native","mcp_servers":null}`,
		`{"sessionId":"native","mcp_servers":[{"name":"other","status":"unknown"}]}`,
	} {
		conv.handleNotification(claudeMCPServersMethod, []byte(params))
	}
	if conv.reportedServers["saved"].Status != "ready" {
		t.Fatalf("incomplete inventory erased state: %+v", conv.reportedServers)
	}
	for len(conv.events) > 0 {
		event := <-conv.events
		if event.MCPServersInitial || len(event.MCPServers) != 1 || event.MCPServers[0].Name != "other" {
			t.Fatalf("incomplete inventory retired a known server: %+v", event)
		}
	}
}

// Claude Code's own running/idle report becomes provider.state, so a cycle the
// agent starts without an ACP prompt still shows as work.
func TestClaudeSDKSessionStateBecomesProviderState(t *testing.T) {
	conv := &conversation{
		log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		sessionID: "claude-session",
		events:    make(chan ports.ChatEvent, 8),
	}
	notify := func(params string) {
		t.Helper()
		if !conv.handleNotification(claudeSDKMessageMethod, []byte(params)) {
			t.Fatalf("%s was not handled", claudeSDKMessageMethod)
		}
	}

	notify(`{"sessionId":"claude-session","message":{"type":"system","subtype":"session_state_changed","state":"running"},"_meta":{"` +
		persistenthost.ACPEventIDMetaKey + `":"ev-1"}}`)
	notify(`{"sessionId":"claude-session","message":{"type":"system","subtype":"session_state_changed","state":"idle"}}`)
	// Ignored: an approval reports requires_action itself, other sessions and
	// other SDK messages say nothing about this conversation's work.
	notify(`{"sessionId":"claude-session","message":{"type":"system","subtype":"session_state_changed","state":"requires_action"}}`)
	notify(`{"sessionId":"other-session","message":{"type":"system","subtype":"session_state_changed","state":"running"}}`)
	notify(`{"sessionId":"claude-session","message":{"type":"assistant"}}`)

	want := []struct {
		status  domain.ThreadStatus
		eventID string
	}{{domain.ThreadStatusActive, "ev-1:0"}, {domain.ThreadStatusIdle, ""}}
	for _, w := range want {
		select {
		case event := <-conv.events:
			if event.Kind != ports.ChatEventProviderState || event.ThreadState == nil ||
				event.ThreadState.Status != w.status || event.ProviderEventID != w.eventID {
				t.Fatalf("event = %+v (state %+v), want provider.state %s with id %q", event, event.ThreadState, w.status, w.eventID)
			}
		default:
			t.Fatalf("missing provider.state %s", w.status)
		}
	}
	select {
	case event := <-conv.events:
		t.Fatalf("unexpected event %+v", event)
	default:
	}
}

func TestClaudeStartMessageReportsItsToolServers(t *testing.T) {
	conv := &conversation{
		log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		sessionID: "claude-session",
		events:    make(chan ports.ChatEvent, 8),
	}
	start := `{"sessionId":"claude-session","message":{"type":"system","subtype":"init","mcp_servers":[` +
		`{"name":"ao","status":"connected"},{"name":"claude_agent_acp","status":"connected"},{"name":"linear","status":"pending"},` +
		`{"name":"claude.ai Notion","status":"needs-auth"},{"name":"plugin:docs:docs","status":"failed"}]}}`
	for _, params := range []string{start, start, `{"sessionId":"other-session","message":{"type":"system","subtype":"init","mcp_servers":[{"name":"x","status":"connected"}]}}`} {
		if !conv.handleNotification(claudeSDKMessageMethod, []byte(params)) {
			t.Fatalf("%s was not handled", claudeSDKMessageMethod)
		}
	}
	event := <-conv.events
	want := []ports.ChatMCPServer{{Name: "ao", Status: "ready"}, {Name: "linear", Status: "starting"}, {Name: "claude.ai Notion", Status: "needs-auth", FailureReason: "signInElsewhere"}, {Name: "plugin:docs:docs", Status: "failed"}}
	if event.Kind != ports.ChatEventMCPServers || len(event.MCPServers) != len(want) {
		t.Fatalf("event = %+v", event)
	}
	for i, server := range event.MCPServers {
		if server != want[i] {
			t.Fatalf("server %d = %+v, want %+v", i, server, want[i])
		}
	}
	select {
	case again := <-conv.events:
		t.Fatalf("an unchanged list or another session's list was reported: %+v", again)
	default:
	}
	settled := `{"sessionId":"claude-session","message":{"type":"system","subtype":"init","mcp_servers":[{"name":"ao","status":"connected"},{"name":"linear","status":"connected"}]}}`
	conv.handleNotification(claudeSDKMessageMethod, []byte(settled))
	later := []ports.ChatMCPServer{{Name: "linear", Status: "ready"}, {Name: "claude.ai Notion", Status: "disabled"}, {Name: "plugin:docs:docs", Status: "disabled"}}
	event = <-conv.events
	if len(event.MCPServers) != len(later) {
		t.Fatalf("a changed list = %+v", event)
	}
	for i, server := range event.MCPServers {
		if server != later[i] {
			t.Fatalf("change %d = %+v, want %+v", i, server, later[i])
		}
	}
	conv.handleNotification(claudeSDKMessageMethod, []byte(`{"sessionId":"claude-session","message":{"type":"system","subtype":"init","mcp_servers":[{"name":"claude_agent_acp","status":"connected"}]}}`))
	if event := <-conv.events; len(event.MCPServers) != 2 || event.MCPServers[0].Status != "disabled" || event.MCPServers[1].Status != "disabled" {
		t.Fatalf("an empty list = %+v", event)
	}
}

func TestClaudeSignedInServerIsReported(t *testing.T) {
	conv := &conversation{
		log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		sessionID: "claude-session",
		events:    make(chan ports.ChatEvent, 8),
	}
	conv.handleNotification(claudeSDKMessageMethod, []byte(`{"sessionId":"claude-session","message":{"type":"system","subtype":"init","mcp_servers":[{"name":"tracker","status":"needs-auth"}]}}`))
	if event := <-conv.events; event.MCPServers[0] != (ports.ChatMCPServer{Name: "tracker", Status: "needs-auth"}) {
		t.Fatalf("before sign-in = %+v", event)
	}
	for _, params := range []string{
		`{"sessionId":"other-session","mcp_servers":[{"name":"tracker","status":"connected"}]}`,
		`{"sessionId":"claude-session","mcp_servers":[{"name":"tracker","status":"connected"}]}`,
	} {
		if !conv.handleNotification(claudeMCPServersMethod, []byte(params)) {
			t.Fatalf("%s was not handled", claudeMCPServersMethod)
		}
	}
	if event := <-conv.events; len(event.MCPServers) != 1 || event.MCPServers[0] != (ports.ChatMCPServer{Name: "tracker", Status: "ready"}) {
		t.Fatalf("after sign-in = %+v", event)
	}
	conv.handleNotification(claudeMCPServersMethod, []byte(`{"sessionId":"claude-session","mcp_servers":[{"name":"tracker","status":"failed","error":"token exchange failed"}]}`))
	if event := <-conv.events; event.MCPServers[0] != (ports.ChatMCPServer{Name: "tracker", Status: "failed", Error: "token exchange failed"}) {
		t.Fatalf("a failed sign-in = %+v", event)
	}
	retried := []byte(`{"sessionId":"claude-session","mcp_servers":[{"name":"tracker","status":"failed","error":"invalid_grant"}]}`)
	conv.handleNotification(claudeMCPServersMethod, retried)
	if event := <-conv.events; event.MCPServers[0] != (ports.ChatMCPServer{Name: "tracker", Status: "failed", Error: "invalid_grant"}) {
		t.Fatalf("a new error = %+v", event)
	}
	conv.handleNotification(claudeMCPServersMethod, retried)
	timedOut := []byte(`{"sessionId":"claude-session","mcp_servers":[{"name":"tracker","status":"needs-auth","error":"The sign-in timed out. Start again.","failureReason":"signInFailed"}]}`)
	conv.handleNotification(claudeMCPServersMethod, timedOut)
	if event := <-conv.events; event.MCPServers[0] != (ports.ChatMCPServer{Name: "tracker", Status: "needs-auth", Error: "The sign-in timed out. Start again.", FailureReason: "signInFailed"}) {
		t.Fatalf("an expired sign-in = %+v", event)
	}
	conv.handleNotification(claudeMCPServersMethod, []byte(`{"sessionId":"claude-session","mcp_servers":[{"name":"tracker","status":"pending"}]}`))
	if event := <-conv.events; event.MCPServers[0] != (ports.ChatMCPServer{Name: "tracker", Status: "starting"}) {
		t.Fatalf("a new attempt = %+v", event)
	}
	conv.handleNotification(claudeMCPServersMethod, timedOut)
	if event := <-conv.events; event.MCPServers[0].Error != "The sign-in timed out. Start again." {
		t.Fatalf("a second expired sign-in = %+v", event)
	}
	select {
	case extra := <-conv.events:
		t.Fatalf("an unchanged or foreign list was reported: %+v", extra)
	default:
	}
}

func TestClaudePromptSuggestionBecomesChatEvent(t *testing.T) {
	conv := &conversation{
		log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		sessionID: "claude-session",
		events:    make(chan ports.ChatEvent, 8),
	}
	for _, params := range []string{
		`{"sessionId":"other-session","message":{"type":"prompt_suggestion","suggestion":"not ours"}}`,
		`{"sessionId":"claude-session","message":{"type":"prompt_suggestion","suggestion":"   "}}`,
		`{"sessionId":"claude-session","message":{"type":"prompt_suggestion","suggestion":" Run the tests \n"}}`,
	} {
		if !conv.handleNotification(claudeSDKMessageMethod, []byte(params)) {
			t.Fatalf("%s was not handled", claudeSDKMessageMethod)
		}
	}
	if event := <-conv.events; event.Kind != ports.ChatEventPromptSuggestion || event.Text != "Run the tests" {
		t.Fatalf("event = %+v", event)
	}
	select {
	case event := <-conv.events:
		t.Fatalf("unexpected event %+v", event)
	default:
	}
}
