package controllers_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/agentmcp"
)

func TestChatMCPMissingServerEnvelope(t *testing.T) {
	for _, lan := range []bool{false, true} {
		for _, missing := range []bool{false, true} {
			err := errors.New("synthetic provider detail")
			wantStatus, wantCode, wantKind := http.StatusInternalServerError, "INTERNAL_ERROR", "internal"
			if missing {
				err = fmt.Errorf("%w: %w", ports.ErrChatMCPServerNotFound, err)
				wantStatus, wantCode, wantKind = http.StatusConflict, "CHAT_MCP_SERVER_NOT_FOUND", "conflict"
			}
			r := chi.NewRouter()
			r.Use(middleware.RequestID)
			(&controllers.ConversationsController{Svc: &refusedChatMCP{err: err}}).Register(r)
			req := httptest.NewRequest(http.MethodPost, "/sessions/example/conversation/mcp/enabled", strings.NewReader(`{"server":"tracker","enabled":false}`))
			req.Header.Set("X-Request-Id", "synthetic-request")
			if lan {
				req = req.WithContext(requestscope.WithLAN(req.Context()))
			}
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, req)
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if rec.Code != wantStatus || body["code"] != wantCode || body["error"] != wantKind || body["requestId"] != "synthetic-request" || len(body) != 4 || strings.Contains(rec.Body.String(), "synthetic provider detail") {
				t.Fatalf("lan=%t missing=%t: %d %s", lan, missing, rec.Code, rec.Body.String())
			}
			if missing && body["message"] != "This tool server is no longer available in the live session. Check the connector list and try again." {
				t.Fatalf("missing-server guidance = %v", body["message"])
			}
		}
	}
}

type refusedChatMCP struct {
	controllers.ConversationService
	err error
}

func (f *refusedChatMCP) SetMCPServerEnabled(context.Context, domain.SessionID, string, bool) error {
	return f.err
}

type lanAgentMCP struct {
	controllers.AgentMCPService
	added   []string
	toggled []string
}

func (f *lanAgentMCP) SetEnabled(_ context.Context, _ domain.AgentHarness, name string, enabled bool) error {
	f.toggled = append(f.toggled, fmt.Sprintf("%s=%t", name, enabled))
	return nil
}

type lanChatMCP struct {
	controllers.ConversationService
	toggled []string
}

func (f *lanChatMCP) SetMCPServerEnabled(_ context.Context, _ domain.SessionID, name string, enabled bool) error {
	f.toggled = append(f.toggled, fmt.Sprintf("%s=%t", name, enabled))
	return nil
}

func serveLAN(register func(chi.Router), lan bool, path, body string) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	register(r)
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	if lan {
		req = req.WithContext(requestscope.WithLAN(req.Context()))
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func (f *lanAgentMCP) List(context.Context, domain.AgentHarness) ([]agentmcp.Server, error) {
	return []agentmcp.Server{
		{Name: "local", Transport: "stdio", Target: "npx -y server --api-key=sk-private"},
		{Name: "remote", Transport: "http", Target: "https://user:pw@mcp.example.com/mcp?key=sk-private", Detail: "Failed: https://user:pw@mcp.example.com/mcp?key=sk-private"},
	}, nil
}

func (f *lanAgentMCP) Add(_ context.Context, _ domain.AgentHarness, name, _ string) error {
	f.added = append(f.added, name)
	return nil
}

func serveAgentMCP(svc controllers.AgentMCPService, lan bool, method, body string) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	(&controllers.AgentMCPController{Svc: svc}).Register(r)
	req := httptest.NewRequest(method, "/agents/claude-code/mcp-servers", strings.NewReader(body))
	if lan {
		req = req.WithContext(requestscope.WithLAN(req.Context()))
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

// The fork's connector rules for a caller on another machine also hold for an
// agent's own tool servers: no secrets in the list, and no new server that runs
// a command or points at this machine.
func TestAgentMCPServersOverLANFollowConnectorRules(t *testing.T) {
	svc := &lanAgentMCP{}
	if body := serveAgentMCP(svc, false, http.MethodGet, "").Body.String(); !strings.Contains(body, "sk-private") {
		t.Fatalf("local list = %s, want the stored targets", body)
	}
	body := serveAgentMCP(svc, true, http.MethodGet, "").Body.String()
	if strings.Contains(body, "sk-private") || strings.Contains(body, "user:pw") || !strings.Contains(body, "npx") || !strings.Contains(body, "mcp.example.com") {
		t.Fatalf("LAN list = %s, want the command name and host without secrets", body)
	}
	for _, target := range []string{"npx -y server", "http://localhost:3000/mcp", " http://127.0.0.1/mcp"} {
		rec := serveAgentMCP(svc, true, http.MethodPost, `{"name":"x","target":"`+target+`"}`)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("LAN add %q = %d %s, want 403", target, rec.Code, rec.Body.String())
		}
	}
	if len(svc.added) != 0 {
		t.Fatalf("refused servers were added: %v", svc.added)
	}
	if rec := serveAgentMCP(svc, true, http.MethodPost, `{"name":"ok","target":"https://mcp.example.com/mcp"}`); rec.Code >= 300 {
		t.Fatalf("LAN add of a remote server = %d %s", rec.Code, rec.Body.String())
	}
	if rec := serveAgentMCP(svc, false, http.MethodPost, `{"name":"cmd","target":"npx -y server"}`); rec.Code >= 300 {
		t.Fatalf("local add of a command server = %d %s", rec.Code, rec.Body.String())
	}
}

// Turning a server on starts it as surely as adding it does.
func TestAgentMCPEnableOverLANRefusesCommandServers(t *testing.T) {
	svc := &lanAgentMCP{}
	register := (&controllers.AgentMCPController{Svc: svc}).Register
	for _, tt := range []struct {
		name   string
		lan    bool
		server string
		on     bool
		want   int
	}{
		{name: "command server", lan: true, server: "local", on: true, want: http.StatusForbidden},
		{name: "unknown server", lan: true, server: "nope", on: true, want: http.StatusForbidden},
		{name: "remote server", lan: true, server: "remote", on: true, want: http.StatusNoContent},
		{name: "turning a command server off", lan: true, server: "local", want: http.StatusNoContent},
		{name: "on this machine", server: "local", on: true, want: http.StatusNoContent},
	} {
		rec := serveLAN(register, tt.lan, "/agents/codex/mcp-servers/enabled", fmt.Sprintf(`{"name":%q,"enabled":%t}`, tt.server, tt.on))
		if rec.Code != tt.want {
			t.Errorf("%s: %d %s, want %d", tt.name, rec.Code, rec.Body.String(), tt.want)
		}
	}
	if got := strings.Join(svc.toggled, " "); got != "remote=true local=false local=true" {
		t.Errorf("toggled %q", got)
	}
}

// A chat's own tool servers are named only, so another machine cannot turn one on.
func TestChatToolServerEnableOverLANIsRefused(t *testing.T) {
	svc := &lanChatMCP{}
	register := (&controllers.ConversationsController{Svc: svc}).Register
	const path = "/sessions/p-1/conversation/mcp/enabled"
	if rec := serveLAN(register, true, path, `{"server":"x","enabled":true}`); rec.Code != http.StatusForbidden {
		t.Errorf("LAN enable = %d %s, want 403", rec.Code, rec.Body.String())
	}
	for _, call := range []struct {
		lan  bool
		body string
	}{{lan: true, body: `{"server":"x","enabled":false}`}, {body: `{"server":"x","enabled":true}`}} {
		if rec := serveLAN(register, call.lan, path, call.body); rec.Code != http.StatusNoContent {
			t.Errorf("%+v = %d %s", call, rec.Code, rec.Body.String())
		}
	}
	if got := strings.Join(svc.toggled, " "); got != "x=false x=true" {
		t.Errorf("toggled %q", got)
	}
}
