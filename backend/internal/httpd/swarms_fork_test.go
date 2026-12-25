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
	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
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
		"/swarm-1?projectId=api": false, "/swarm-1?projectId=web": true, "/swarm-1": true,
		"/swarm-1/feed?projectId=api": false, "/swarm-1/feed?projectId=web": true, "/swarm-1/feed": true} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/swarms"+query, nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if got := strings.Contains(w.Body.String(), "GRANT_REFUSED"); got != refused {
			t.Errorf("%q: %d %s, refused want %v", query, w.Code, w.Body.String(), refused)
		}
	}
}

// noStatus reports no live status, so a feed reads the stored turns.
type noStatus struct{}

func (noStatus) Goal(context.Context, domain.SessionID, string) (domain.TaskStatus, error) {
	return domain.TaskStatus{}, errors.New("no status")
}

func (noStatus) Worker(context.Context, domain.SessionID) (domain.TaskStatus, error) {
	return domain.TaskStatus{}, errors.New("no status")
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
	swarms := swarmsvc.New(swarmsvc.Deps{Store: store, Reader: noStatus{}, Log: slog.New(slog.DiscardHandler)})
	page, err := swarms.List(ctx, "", domain.SwarmFilter{}, "")
	if err != nil || len(page.Swarms) != 1 {
		t.Fatalf("seeded swarms = %+v, %v", page.Swarms, err)
	}

	registry, err := access.LoadRegistry(access.TokensPath(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouterWithControl(config.Config{}, slog.New(slog.DiscardHandler), nil, APIDeps{Access: registry, Swarms: swarms}, ControlDeps{})

	// The last case also sends a session of another project.
	for _, tc := range []struct {
		project string
		session domain.SessionID
		found   bool
	}{{project: "api", found: true}, {project: "web"}, {project: "web", session: boss.ID}} {
		grant, err := access.NewGrant(access.LevelRead, []string{tc.project}, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		_, secret, err := registry.Create(tc.project+" reader "+string(tc.session), grant, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		get := func(path string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/swarms"+path+"?projectId="+tc.project, nil)
			req.Header.Set("Authorization", "Bearer "+secret)
			req.Header.Set(caller.Header, string(tc.session))
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			return w
		}
		status, refusal, total := http.StatusNotFound, "SWARM_NOT_FOUND", `"total":0`
		if tc.found {
			status, refusal, total = http.StatusOK, `"swarm":`, `"total":1`
		}
		if w := get("/" + page.Swarms[0].ID); w.Code != status || !strings.Contains(w.Body.String(), refusal) {
			t.Errorf("%+v one swarm: %d %s", tc, w.Code, w.Body.String())
		}
		if w := get("/" + page.Swarms[0].ID + "/feed"); w.Code != status || (w.Code == http.StatusOK) != strings.Contains(w.Body.String(), `"entries":`) {
			t.Errorf("%+v feed: %d %s", tc, w.Code, w.Body.String())
		}
		if w := get(""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), total) {
			t.Errorf("%+v list: %d %s", tc, w.Code, w.Body.String())
		}
	}
}
