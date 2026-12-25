package httpd

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	swarmsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/swarm"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestATokenReadsOnlyItsProjectsSwarms(t *testing.T) {
	registry, err := access.LoadRegistry(access.TokensPath(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	grant, err := access.NewGrant(access.LevelRead, []string{"api"}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	_, secret, err := registry.Create("api reader", grant, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouterWithControl(config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, APIDeps{Access: registry}, ControlDeps{})

	for query, refused := range map[string]bool{"?projectId=api": false, "?projectId=web": true, "": true, "?sessionId=web-1": true,
		"/swarm-1?projectId=api": false, "/swarm-1?projectId=web": true, "/swarm-1": true} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/swarms"+query, nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if got := strings.Contains(w.Body.String(), "GRANT_REFUSED"); got != refused {
			t.Errorf("%q: %d %s, refused want %v", query, w.Code, w.Body.String(), refused)
		}
	}
}

func TestATokenForAnotherProjectDoesNotFindASwarm(t *testing.T) {
	ctx, at := context.Background(), time.Now().UTC()
	store := sqlitetest.MustOpen(t)
	for _, id := range []string{"api", "web"} {
		if err := store.UpsertProject(ctx, domain.ProjectRecord{ID: id, Path: t.TempDir(), RegisteredAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	boss, err := store.CreateSession(ctx, domain.SessionRecord{ProjectID: "api", Kind: domain.KindOrchestrator,
		Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeChat, CreatedAt: at, UpdatedAt: at,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: at}})
	if err != nil {
		t.Fatal(err)
	}
	conv, err := store.CreateConversation(ctx, "conv-1", domain.ConversationScopeSession, "api", boss.ID, at)
	if err != nil {
		t.Fatal(err)
	}
	goal := domain.ConversationMessage{ID: "message-1", Role: domain.MessageRoleUser, Origin: domain.MessageOriginHuman,
		ClientMessageID: domain.GoalMessageIDPrefix + "1", Text: "goal"}
	if _, err := store.AppendUserMessage(ctx, conv.ID, boss.ID, "generation", goal, "turn-1", at); err != nil {
		t.Fatal(err)
	}
	swarms := swarmsvc.New(swarmsvc.Deps{Store: store, Log: slog.New(slog.DiscardHandler)})
	page, err := swarms.List(ctx, "", domain.SwarmFilter{}, "")
	if err != nil || len(page.Swarms) != 1 {
		t.Fatalf("seeded swarms = %+v, %v", page.Swarms, err)
	}

	registry, err := access.LoadRegistry(access.TokensPath(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouterWithControl(config.Config{}, slog.New(slog.DiscardHandler), nil, APIDeps{Access: registry, Swarms: swarms}, ControlDeps{})

	for project, want := range map[string]int{"api": http.StatusOK, "web": http.StatusNotFound} {
		grant, err := access.NewGrant(access.LevelRead, []string{project}, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		_, secret, err := registry.Create(project+" reader", grant, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/swarms/"+page.Swarms[0].ID+"?projectId="+project, nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want || (want == http.StatusNotFound) != strings.Contains(w.Body.String(), "SWARM_NOT_FOUND") {
			t.Errorf("a token for %s: %d %s, want %d", project, w.Code, w.Body.String(), want)
		}
	}
}
