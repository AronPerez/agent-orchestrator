package sessionmanager

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	browsersvc "github.com/aoagents/agent-orchestrator/backend/internal/service/browser"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestWorkerBriefNamesTheSessionThatStartedIt(t *testing.T) {
	const brief = "Add the export.\n\n- one\n- two"
	for _, tc := range []struct {
		name            string
		async           bool
		caller          string // "" is a person: the app, or a shell outside a session
		attributed      bool
		differentParent bool
		remote          bool // the start call names a session of another computer
		olderCommand    bool // it names only the parent
	}{
		{name: "spawn from a session", caller: "spawner", attributed: true},
		{name: "background start from a session", async: true, caller: "spawner", attributed: true},
		{name: "explicit parent differs from author", caller: "spawner", attributed: true, differentParent: true},
		{name: "person", caller: ""},
		{name: "person, background start", async: true, caller: ""},
		{name: "caller this daemon does not know", caller: "elsewhere-1"},
		{name: "session of another computer", remote: true},
		{name: "session of another computer, background start", async: true, remote: true},
		{name: "session of another computer, older command", olderCommand: true},
		{name: "session of another computer, older command, background start", async: true, olderCommand: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dataDir := t.TempDir()
			st := sqlitetest.MustOpenAt(t, dataDir)
			if err := st.UpsertProject(ctx, domain.ProjectRecord{
				ID: string(chatTestProject), Path: dataDir, Config: testRoleAgents(), RegisteredAt: time.Now(),
			}); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			spawner, err := st.CreateSession(ctx, domain.SessionRecord{
				ProjectID: chatTestProject, Kind: domain.KindOrchestrator, Harness: domain.HarnessCodex,
				DisplayName: "Release planning", CreatedAt: now, UpdatedAt: now,
			})
			if err != nil {
				t.Fatal(err)
			}
			provider := newIntegrationChatConversation("provider-thread")
			var nextID atomic.Int64
			service := chatsvc.New(chatsvc.Options{
				Store: st, Sessions: st,
				Drivers: integrationChatRegistry{domain.HarnessCodex: integrationChatDriver{
					harness: domain.HarnessCodex,
					start:   func() ports.ChatConversation { return provider },
				}},
				Log:   slog.New(slog.DiscardHandler),
				NewID: func() string { return fmt.Sprintf("brief-%d", nextID.Add(1)) },
			})
			t.Cleanup(func() { service.StopAll(context.Background()) })
			m := New(Deps{
				Runtime: &fakeRuntime{}, Agents: fakeAgents{}, Workspace: &fakeWorkspace{path: t.TempDir()},
				Store: st, Messenger: &fakeMessenger{}, Chat: realQueueDrainLauncher{integrationChatLauncher{service: service}},
				Lifecycle: lifecycle.New(st, nil), DataDir: dataDir,
				LookPath: func(string) (string, error) { return "/bin/true", nil },
				Logger:   slog.New(slog.DiscardHandler),
			})
			m.browserCapabilities = browsersvc.NewAuthority()
			m.runBackground = func(work func()) { work() }

			from := tc.caller
			if from == "spawner" {
				from = string(spawner.ID)
			}
			request := ctx
			if from != "" {
				request = caller.With(ctx, from)
			}
			cfg := asyncChatSpawnConfig(brief)
			cfg.Async = tc.async
			if tc.differentParent {
				parent, err := st.CreateSession(ctx, domain.SessionRecord{
					ProjectID: chatTestProject, Kind: domain.KindOrchestrator, Harness: domain.HarnessCodex,
					DisplayName: "Lineage parent", CreatedAt: now, UpdatedAt: now,
				})
				if err != nil {
					t.Fatal(err)
				}
				cfg.ParentSessionID = parent.ID
			}
			if tc.remote || tc.olderCommand {
				// Its id is also a session's here, which did not write the brief.
				cfg.ParentHostID, cfg.ParentSessionID = "h_laptop", spawner.ID
			}
			if tc.remote {
				cfg.SenderName, cfg.SenderHost = "repo-2 on laptop", domain.SenderHost{HostID: "h_laptop", SessionID: string(spawner.ID)}
			}
			rec, _, _, err := m.Spawn(request, cfg)
			if err != nil {
				t.Fatal(err)
			}
			if tc.differentParent && rec.ParentSessionID != cfg.ParentSessionID {
				t.Fatalf("parent = %q, want %q", rec.ParentSessionID, cfg.ParentSessionID)
			}

			conversation, err := st.ConversationForSession(ctx, rec.ID)
			if err != nil {
				t.Fatal(err)
			}
			snapshot, err := st.LoadConversationSnapshot(ctx, conversation.ID)
			if err != nil || len(snapshot.Messages) != 1 {
				t.Fatalf("messages = %+v, err = %v", snapshot.Messages, err)
			}
			got := snapshot.Messages[0]
			// The row stays the brief it always was, so retry, skills and the queue treat it as before.
			if got.Origin != domain.MessageOriginHuman || got.Text != brief {
				t.Fatalf("stored brief = origin %q, text %q", got.Origin, got.Text)
			}
			if tc.remote {
				if got.SenderSessionID != "" || got.SenderProjectID != "" || got.SenderDisplayName != cfg.SenderName ||
					got.SenderHost != cfg.SenderHost || !domain.IsSessionBrief(got.ClientMessageID) {
					t.Fatalf("sender = %q %q %q %+v, client id %q", got.SenderSessionID, got.SenderProjectID, got.SenderDisplayName, got.SenderHost, got.ClientMessageID)
				}
			} else if tc.attributed {
				if got.SenderSessionID != string(spawner.ID) || got.SenderDisplayName != "Release planning" ||
					got.SenderProjectID != string(chatTestProject) || !strings.HasPrefix(got.ClientMessageID, domain.SessionBriefClientIDPrefix) {
					t.Fatalf("sender = %q %q %q, client id %q", got.SenderSessionID, got.SenderDisplayName, got.SenderProjectID, got.ClientMessageID)
				}
			} else if got.SenderSessionID != "" || got.SenderDisplayName != "" || got.ClientMessageID != "" {
				t.Fatalf("a plain brief carries sender %q %q, client id %q", got.SenderSessionID, got.SenderDisplayName, got.ClientMessageID)
			}
			provider.mu.Lock()
			defer provider.mu.Unlock()
			if len(provider.sent) != 1 || provider.sent[0].Text != brief {
				t.Fatalf("provider prompts = %+v, want the brief as written", provider.sent)
			}
		})
	}
}

// Only a worker a session starts for itself takes its name: a session that
// runs an automation, moves or forks one did not write that brief.
func TestBriefSenderOnlyForAWorkerASessionStarts(t *testing.T) {
	run := domain.AutomationRunID("run-1")
	worker := ports.SpawnConfig{Kind: domain.KindWorker}
	for _, tc := range []struct {
		name string
		edit func(*ports.SpawnConfig)
		want domain.SessionID
	}{
		{name: "worker", edit: func(*ports.SpawnConfig) {}, want: "spawner-1"},
		{name: "orchestrator", edit: func(c *ports.SpawnConfig) { c.Kind = domain.KindOrchestrator }},
		{name: "subagent", edit: func(c *ports.SpawnConfig) { c.Kind = domain.KindSubagent }},
		{name: "automation run", edit: func(c *ports.SpawnConfig) { c.AutomationRunID = &run }},
		{name: "moved from another machine", edit: func(c *ports.SpawnConfig) { c.MovedHere = true }},
		{name: "transfer", edit: func(c *ports.SpawnConfig) { c.Transfer = &ports.SpawnTransfer{} }},
		{name: "fork", edit: func(c *ports.SpawnConfig) { c.Fork = &ports.SpawnFork{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := worker
			tc.edit(&cfg)
			got := ports.BriefSender(withBriefSender(caller.With(context.Background(), "spawner-1"), cfg))
			if got != tc.want {
				t.Fatalf("sender = %q, want %q", got, tc.want)
			}
		})
	}
}
