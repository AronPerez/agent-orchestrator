package controllers_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/controllers"
	"github.com/aoagents/agent-orchestrator/backend/internal/notify"
	decisionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/decision"
	notificationsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/notification"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

// End to end through the real ledger, notification projector, store and
// route: the phone app sees each call raised on this machine once, as a
// needs-input row for the session that asked; synced copies of other
// machines' calls stay off its feed and badge. The desktop view is unchanged.
func TestNotificationsAPI_PhoneViewOfDecisionCallsEndToEnd(t *testing.T) {
	ctx := context.Background()
	store := sqlitetest.MustOpen(t)
	now := time.Now().UTC().Truncate(time.Second)
	if err := store.UpsertProject(ctx, domain.ProjectRecord{ID: "shop", Path: "/tmp/shop", RegisteredAt: now}); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	sess, err := store.CreateSession(ctx, domain.SessionRecord{
		ProjectID: "shop", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode,
		Activity: domain.Activity{State: domain.ActivityWaitingInput, LastActivityAt: now}, CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	raise := func(entryID, origin, callID string, owner domain.SessionID, at time.Time) {
		t.Helper()
		payload, err := json.Marshal(domain.DecisionRaisedPayload{
			Title: "Keep or revert the merge?", Context: "Two held PRs merged.",
			Options: []domain.DecisionOption{
				{Label: "Keep", Consequence: "Leave both merged.", Recommended: true},
				{Label: "Revert", Consequence: "Open revert PRs."},
			},
			ProjectID: "shop", ProjectName: "Shop", OwnerSessionID: owner, OwnerSessionName: string(owner),
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := store.AppendDecisionEntry(ctx, domain.DecisionEntry{
			ID: entryID, Origin: origin, CallID: callID, Kind: domain.DecisionKindRaised, Payload: payload,
			WrittenAt: at, AuthorKind: domain.DecisionAuthorSession, AuthorSession: owner,
		}, at); err != nil {
			t.Fatalf("raise %s: %v", callID, err)
		}
	}
	raise("e_here", "h_here", "dec_here", sess.ID, now.Add(time.Second))
	// Another machine's call, synced here. Its owner id is the same string as a
	// local session: session ids are per machine, so it must never resolve.
	raise("e_synced", "h_other", "dec_synced", sess.ID, now.Add(2*time.Second))
	raise("e_gone", "h_here", "dec_gone", "shop-deleted", now.Add(3*time.Second))

	writer := notify.New(notify.Deps{Store: store, Publisher: notify.NewHub(), Barrier: &sync.Mutex{}})
	if _, _, err := store.CreateNotification(ctx, domain.NotificationRecord{
		ID: "ntf_input", SessionID: sess.ID, ProjectID: "shop", Type: domain.NotificationNeedsInput,
		Title: "worker needs your input", Status: domain.NotificationUnread, CreatedAt: now,
	}); err != nil {
		t.Fatalf("seed needs-input row: %v", err)
	}
	projector := decisionsvc.NewNotificationProjector(decisionsvc.NotificationProjectorDeps{
		Store: store, Writer: writer, HostID: "h_here", Now: func() time.Time { return now.Add(4 * time.Second) },
	})
	if err := projector.Reconcile(ctx); err != nil {
		t.Fatalf("project decision notifications: %v", err)
	}

	notifier := notificationsvc.New(notificationsvc.Deps{Store: store})
	notifier.SetPhoneScope("h_here", notificationsvc.StoreDecisionOwners{HostID: "h_here", Calls: store, Sessions: store})
	srv := httptest.NewServer(httpd.NewRouterWithControl(config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
		httpd.APIDeps{Notifications: notifier}, httpd.ControlDeps{}))
	t.Cleanup(srv.Close)

	type row struct {
		ID        string `json:"id"`
		Type      string `json:"type"`
		SessionID string `json:"sessionId"`
		PRURL     string `json:"prUrl"`
		Body      string `json:"body"`
		Target    struct {
			Kind      string `json:"kind"`
			SessionID string `json:"sessionId"`
			CallID    string `json:"callId"`
		} `json:"target"`
	}
	list := func(installID string) (map[string]row, []string, int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/notifications?status=all", nil)
		if err != nil {
			t.Fatal(err)
		}
		if installID != "" {
			req.Header.Set(controllers.InstallIDHeader, installID)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d: %s", resp.StatusCode, raw)
		}
		var page struct {
			Notifications []row `json:"notifications"`
			UnreadCount   int   `json:"unreadCount"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatalf("decode: %v: %s", err, raw)
		}
		byCall := map[string]row{}
		var types []string
		for _, n := range page.Notifications {
			key := n.Target.CallID
			if key == "" {
				key = n.ID
			}
			byCall[key] = n
			types = append(types, n.Type)
		}
		return byCall, types, page.UnreadCount, string(raw)
	}

	desktop, desktopTypes, desktopUnread, _ := list("")
	if len(desktop) != 4 || desktopUnread != 4 {
		t.Fatalf("desktop rows=%v unread=%d, want all 4", desktopTypes, desktopUnread)
	}
	for _, call := range []string{"dec_here", "dec_synced", "dec_gone"} {
		if got := desktop[call]; got.Type != "decision_needed" || got.Target.Kind != "decision" || got.SessionID != "" {
			t.Fatalf("desktop %s = %+v", call, got)
		}
	}

	phone, phoneTypes, phoneUnread, raw := list("phone-install-1")
	if strings.Contains(raw, "decision_needed") || strings.Contains(raw, "dec_synced") {
		t.Fatalf("phone feed carries a decision type or another machine's call: %s", raw)
	}
	if len(phone) != 3 || phoneUnread != 3 {
		t.Fatalf("phone rows=%v unread=%d, want 3 (no synced copy)", phoneTypes, phoneUnread)
	}
	here := phone["ntf_input"]
	if here.Type != "needs_input" || here.SessionID != string(sess.ID) || here.Target.Kind != "session" {
		t.Fatalf("phone needs-input row changed: %+v", here)
	}
	var asked, gone row
	for _, n := range phone {
		if n.Body != "Keep or revert the merge?" {
			continue
		}
		if n.SessionID != "" {
			asked = n
		} else {
			gone = n
		}
	}
	if asked.Type != "needs_input" || asked.SessionID != string(sess.ID) || asked.Target.Kind != "session" ||
		asked.Target.SessionID != string(sess.ID) || asked.PRURL != "" {
		t.Fatalf("phone decision for a live local session = %+v", asked)
	}
	if gone.Type != "needs_input" || gone.SessionID != "" || gone.Target.Kind != "session" || gone.Target.SessionID != "" {
		t.Fatalf("phone decision whose session is gone = %+v", gone)
	}
}
