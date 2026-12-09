package controllers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/requestscope"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/agentmcp"
)

type lanAgentMCP struct {
	controllers.AgentMCPService
	added []string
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
