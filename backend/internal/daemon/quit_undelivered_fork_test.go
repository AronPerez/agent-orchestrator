package daemon

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

// The two steps of a desktop quit, as the daemon runs them. A waiting message
// ends the same way whichever step closes its chat.
func TestBothQuitStepsCloseWaitingMessagesAsNotDelivered(t *testing.T) {
	for name, held := range map[string]bool{
		"the ordinary stop closes the chat":     false,
		"an interface switch holds the session": true,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store := sqlitetest.MustOpen(t)
			now := time.Now().UTC()
			if err := store.UpsertProject(ctx, domain.ProjectRecord{ID: "shop", Path: t.TempDir(), RegisteredAt: now}); err != nil {
				t.Fatal(err)
			}
			create := func(state domain.ActivityState) domain.SessionRecord {
				record, err := store.CreateSession(ctx, domain.SessionRecord{
					ProjectID: "shop", Kind: domain.KindWorker, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
					Activity: domain.Activity{State: state, LastActivityAt: now}, CreatedAt: now, UpdatedAt: now,
					Metadata: domain.SessionMetadata{Branch: "ao/shop/root", WorkspacePath: t.TempDir()},
				})
				if err != nil {
					t.Fatal(err)
				}
				return record
			}
			// The sender's agent is stopped, so its note stays owed.
			receiver, sender := create(domain.ActivityIdle), create(domain.ActivityExited)
			chat := chatsvc.New(chatsvc.Options{Store: store, Sessions: store, NewID: uuid.NewString, Drivers: &answeringChat{}})
			t.Cleanup(func() { chat.StopAll(context.Background()) })
			if _, err := chat.StartChat(ctx, chatsvc.StartConfig{
				SessionID: receiver.ID, ProjectID: receiver.ProjectID, Harness: receiver.Harness, WorkspacePath: receiver.Metadata.WorkspacePath,
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := chat.Send(ctx, receiver.ID, ports.ChatUserMessage{Text: "work", ClientMessageID: "work"}); err != nil {
				t.Fatal(err)
			}
			waiting, err := chat.Send(ctx, receiver.ID, ports.ChatUserMessage{
				Text: "please check", ClientMessageID: "waiting",
				Origin: domain.MessageOriginAutomation, SenderSessionID: string(sender.ID),
			})
			if err != nil || waiting.State != domain.TurnStateQueued {
				t.Fatalf("second message = %s, %v; want queued", waiting.State, err)
			}
			manager := sessionmanager.New(sessionmanager.Deps{
				Store: store, Chat: chatLauncher{svc: chat}, Lifecycle: lifecycle.New(store, nil),
				Agents: anyAgents{}, Workspace: keptWorkspace{}, DataDir: t.TempDir(),
				LookPath: func(string) (string, error) { return "/bin/true", nil }, Logger: slog.New(slog.DiscardHandler),
			})
			if held {
				if _, _, err := store.CreateSessionInterfaceTransition(ctx, domain.SessionInterfaceTransition{
					ID: "move", SessionID: receiver.ID, SourceMode: domain.SessionModeChat, TargetMode: domain.SessionModeTUI,
					Policy:        domain.SessionInterfaceTransitionInterrupt,
					HistoryPolicy: domain.SessionInterfaceTransitionHistoryStrict,
					Phase:         domain.SessionInterfaceTransitionRequested, CreatedAt: now, UpdatedAt: now,
				}); err != nil {
					t.Fatal(err)
				}
			}
			closedAndOwed := func(when string) {
				t.Helper()
				turn, err := store.TurnByID(ctx, waiting.ID)
				if err != nil || turn.State != domain.TurnStateFailed || turn.ErrorMessage != domain.TurnErrorNeverDelivered {
					t.Fatalf("waiting turn after %s = (%q, %q), %v; want never delivered", when, turn.State, turn.ErrorMessage, err)
				}
				if owed, err := store.ListUndeliveredMessagesOfSender(ctx, sender.ID); err != nil || len(owed) != 1 {
					t.Fatalf("notes owed after %s = %+v, %v; want one", when, owed, err)
				}
			}

			stopErr := manager.StopAgentsForQuit(ctx)
			if held != (stopErr != nil) {
				t.Fatalf("StopAgentsForQuit = %v, refused want %v", stopErr, held)
			}
			if !held {
				closedAndOwed("the first quit step")
			}
			if err := chat.TerminateAll(ctx); err != nil {
				t.Fatalf("TerminateAll: %v", err)
			}
			closedAndOwed("the quit")
		})
	}
}
