package chat_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	store "github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

const a2uiSurface = `[
	{"version":"1.0","createSurface":{"surfaceId":"open-prs"}},
	{"version":"1.0","updateComponents":{"surfaceId":"open-prs","components":[
		{"id":"root","component":"Column","children":["pr-list"]},
		{"id":"pr-list","component":"Table","columns":[{"key":"pr","label":"Pull request","kind":"entity"},{"key":"ci","label":"CI","kind":"status"}],
		 "rows":[{"pr":{"kind":"pullRequest","ref":"acme/app#331"},"ci":{"state":"passed","label":"Checks passed"}}]}]}}]`

func a2uiRows(s store.ConversationSnapshot) []domain.ConversationActivity {
	var rows []domain.ConversationActivity
	for _, a := range s.Activities {
		var d chatsvc.A2UIDetail
		if a.Kind == domain.ActivityKindSystem && json.Unmarshal(a.Detail, &d) == nil && d.Event == "a2ui" {
			rows = append(rows, a)
		}
	}
	return rows
}

func TestPublishA2UILandsOnTheRunningTurn(t *testing.T) {
	h, _ := steerHarness(t)
	ctx := context.Background()

	result, err := h.svc.PublishA2UI(ctx, testSession, chatsvc.A2UIInput{Title: "  Open PRs  ", Messages: json.RawMessage(a2uiSurface)})
	if err != nil {
		t.Fatalf("PublishA2UI: %v", err)
	}
	if result.SurfaceID != "open-prs" || result.Renamed["pr-list"] != "pr_list" {
		t.Fatalf("result = %+v", result)
	}
	snapshot := h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return len(a2uiRows(s)) == 1 })
	row := a2uiRows(snapshot)[0]
	var d chatsvc.A2UIDetail
	if err := json.Unmarshal(row.Detail, &d); err != nil {
		t.Fatal(err)
	}
	if d.A2UI.Title != "Open PRs" || d.A2UI.SurfaceID != "open-prs" || len(d.A2UI.Messages) != 2 || row.Summary != "Open PRs" {
		t.Fatalf("detail = %+v, summary %q", d, row.Summary)
	}
	if strings.Contains(string(d.A2UI.Messages[1]), "pr-list") {
		t.Fatalf("stored messages keep the hyphenated id: %s", d.A2UI.Messages[1])
	}
	if row.ID != result.ActivityID || row.Status != domain.ActivityStatusCompleted {
		t.Fatalf("row = %+v", row)
	}
}

func TestPublishA2UIRefusals(t *testing.T) {
	h, _ := steerHarness(t)
	ctx := context.Background()
	button := `[{"version":"1.0","createSurface":{"surfaceId":"s"}},{"version":"1.0","updateComponents":{"surfaceId":"s","components":[{"id":"root","component":"Button","label":"Merge","action":{"event":{"name":"merge"}}}]}}]`

	if _, err := h.svc.PublishA2UI(ctx, testSession, chatsvc.A2UIInput{Title: "PRs", Messages: json.RawMessage(button)}); !errors.Is(err, chatsvc.ErrA2UIInvalid) || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("button err = %v", err)
	}
	if _, err := h.svc.PublishA2UI(ctx, testSession, chatsvc.A2UIInput{Title: " ", Messages: json.RawMessage(a2uiSurface)}); !errors.Is(err, chatsvc.ErrA2UIInvalid) {
		t.Fatalf("empty title err = %v", err)
	}
	h.a2uiOff.Store(true)
	if _, err := h.svc.PublishA2UI(ctx, testSession, chatsvc.A2UIInput{Title: "PRs", Messages: json.RawMessage(a2uiSurface)}); !errors.Is(err, chatsvc.ErrA2UIDisabled) {
		t.Fatalf("beta off err = %v", err)
	}
	snapshot := h.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return true })
	if n := len(a2uiRows(snapshot)); n != 0 {
		t.Fatalf("%d surfaces stored after refusals", n)
	}
}

func TestPublishA2UIOnlyForMeasuredAgents(t *testing.T) {
	h := newHarnessForHarness(t, domain.HarnessGemini)
	_, err := h.svc.PublishA2UI(context.Background(), testSession, chatsvc.A2UIInput{Title: "PRs", Messages: json.RawMessage(a2uiSurface)})
	if !errors.Is(err, chatsvc.ErrA2UIHarness) {
		t.Fatalf("err = %v, want ErrA2UIHarness", err)
	}
}

func TestPublishA2UIWithoutARunningTurn(t *testing.T) {
	h := newHarnessForHarness(t, domain.HarnessCodex)
	_, err := h.svc.PublishA2UI(context.Background(), testSession, chatsvc.A2UIInput{Title: "PRs", Messages: json.RawMessage(a2uiSurface)})
	if !errors.Is(err, chatsvc.ErrNoActiveTurn) {
		t.Fatalf("err = %v, want ErrNoActiveTurn", err)
	}
}

func TestPublishA2UIFromASideChatStaysInThatSideChat(t *testing.T) {
	h := newSideWorkflow(t, "")
	ctx := context.Background()
	side := h.startedSide(t, "a2ui")
	// The id the side's own tool server publishes under (AO_SESSION_ID).
	h.driver.mu.Lock()
	alias := domain.SessionID(h.driver.configs[len(h.driver.configs)-1].Env["AO_SESSION_ID"])
	fork := h.driver.forks[len(h.driver.forks)-1]
	h.driver.mu.Unlock()
	if alias == "" || alias == testSession {
		t.Fatalf("side session id = %q", alias)
	}
	running := h.awaitSide(t, side.ID, func(s domain.SideSnapshot) bool {
		return len(s.Turns) == 1 && s.Turns[0].State == "running" && s.Turns[0].ProviderTurnID != ""
	}).Turns[0]

	result, err := h.svc.PublishA2UI(ctx, alias, chatsvc.A2UIInput{Title: "Open PRs", Messages: json.RawMessage(a2uiSurface)})
	if err != nil {
		t.Fatalf("publish from the side chat: %v", err)
	}
	snap, err := h.svc.SideSnapshot(ctx, testSession, side.ID, time.Time{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	var detail chatsvc.A2UIDetail
	var found domain.SideActivity
	for _, activity := range snap.Activities {
		if activity.ID == result.ActivityID {
			found = activity
		}
	}
	if err := json.Unmarshal(found.Detail, &detail); err != nil {
		t.Fatalf("no surface on the side chat: %v (%+v)", err, snap.Activities)
	}
	if found.TurnID != running.ID || found.Kind != "system" || found.Status != "completed" || found.Summary != "Open PRs" || detail.Event != "a2ui" || detail.A2UI.SurfaceID != result.SurfaceID {
		t.Fatalf("side activity = %+v detail = %+v", found, detail)
	}
	main := h.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return true })
	if len(main.Activities) != 0 {
		t.Fatalf("the main chat got the side's surface: %+v", main.Activities)
	}

	fork.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: running.ProviderTurnID, TurnState: domain.TurnStateCompleted})
	h.awaitSide(t, side.ID, func(s domain.SideSnapshot) bool { return s.Turns[0].State == "completed" })
	deadline := time.Now().Add(5 * time.Second)
	for {
		_, err = h.svc.PublishA2UI(ctx, alias, chatsvc.A2UIInput{Title: "Late", Messages: json.RawMessage(a2uiSurface)})
		if errors.Is(err, chatsvc.ErrNoActiveTurn) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("publish after the side turn ended = %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
