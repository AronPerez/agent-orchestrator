package chat_test

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// keptHostConversation accepts a reconnect the way the ACP host does.
type keptHostConversation struct {
	*liveReconnectedConversation
	goalFinished bool
	adopted      string
}

func (c *keptHostConversation) ActivateLiveReconnect(_ context.Context, providerTurnID string) error {
	if providerTurnID == "" && !c.goalFinished {
		return ports.ErrChatRecoveryInconclusive
	}
	c.adopted = providerTurnID
	return nil
}

func TestReconnectFollowsTheGoalAnOlderBuildGaveTheCurrentOrchestrator(t *testing.T) {
	for name, finished := range map[string]bool{"agent still working": false, "agent finished while AO was stopped": true} {
		t.Run(name, func(t *testing.T) {
			st := openStore(t)
			ctx := context.Background()
			now := time.Now().UTC()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			const ended = testSession
			must(st.ClaimChatControllerGeneration(ctx, ended, "gen-ended"))
			conversation, err := st.CreateConversation(ctx, "old-conversation", domain.ConversationScopeProject, testProject, ended, now)
			must(err)
			queue := func(owner domain.SessionID, generation, turn, text string) {
				t.Helper()
				_, err := st.AppendUserMessage(ctx, conversation.ID, owner, generation,
					domain.ConversationMessage{ID: "message-" + turn, Text: text, Origin: domain.MessageOriginHuman}, turn, now)
				must(err)
			}
			queue(ended, "gen-ended", "goal-b", "goal B")
			queue(ended, "gen-ended", "goal-c", "goal C")

			current, err := st.CreateSession(ctx, domain.SessionRecord{
				ProjectID: testProject, Kind: domain.KindOrchestrator, Harness: domain.HarnessCodex,
				Mode: domain.SessionModeChat, CreatedAt: now, UpdatedAt: now,
			})
			must(err)
			must(st.ClaimChatControllerGeneration(ctx, current.ID, "gen-current"))
			_, err = st.CreateConversation(ctx, "unused", domain.ConversationScopeProject, testProject, current.ID, now)
			must(err)
			before, err := st.LoadConversationSnapshot(ctx, conversation.ID)
			must(err)
			must(st.CreateAndActivateConversationBranch(ctx, current.ID, domain.ConversationBranch{
				ID: "current-branch", ConversationID: conversation.ID, SessionID: current.ID,
				ProviderConversationID: "thread-current", ParentBranchID: before.Conversation.ActiveBranchID,
				ForkAfterSequence: before.Conversation.LatestSequence, ProviderScopeID: "current-branch",
				ProviderIDsScoped: true, CreatedAt: now,
			}, "gen-current", now))
			batch, err := st.ClaimQueuedBatch(ctx, conversation.ID, true, 1, now)
			must(err)
			if len(batch) != 1 || batch[0].TurnID != "goal-b" {
				t.Fatalf("claimed %+v, want goal B", batch)
			}
			must(st.MarkTurnProviderDeliveryAttempted(ctx, "goal-b"))
			must(st.BindTurnToProvider(ctx, "goal-b", "provider-b", now))
			_, err = st.ProjectProviderEvent(ctx, conversation.ID, current.ID, "gen-current", "", "turn.started",
				`{"kind":"turn.started","providerTurnId":"provider-b"}`, now, func(context.Context) error { return nil })
			must(err)
			old, _, err := st.GetSession(ctx, ended)
			must(err)
			old.IsTerminated = true
			must(st.UpdateSession(ctx, old))

			must(st.SettleEndedOrchestratorTurns(ctx, now))

			provider := &keptHostConversation{
				liveReconnectedConversation: &liveReconnectedConversation{
					nativeHistoryConversation: &nativeHistoryConversation{fakeConversation: newFakeConversation()},
				},
				goalFinished: finished,
			}
			provider.providerConversationID = "thread-current"
			var ids atomic.Int32
			service := chatsvc.New(chatsvc.Options{
				NewID: func() string { return fmt.Sprintf("old-goals-%d", ids.Add(1)) },
				Store: st, Reader: fullSnapshotReader(st), Sessions: st,
				Drivers: fakeRegistry{driver: fakeDriver{conv: provider}},
				Log:     slog.New(slog.DiscardHandler),
			})
			t.Cleanup(func() { service.StopAll(context.Background()) })
			controller, err := service.Start(ctx, chatsvc.StartConfig{
				SessionID: current.ID, ProjectID: testProject, Kind: domain.KindOrchestrator,
				Harness: domain.HarnessCodex, WorkspacePath: t.TempDir(), ProviderConversationID: "thread-current",
			})
			if err != nil {
				t.Fatalf("reconnect the current orchestrator: %v", err)
			}
			if provider.adopted == "provider-b" {
				provider.emit(ports.ChatEvent{
					Kind: ports.ChatEventMessageCompleted, ProviderTurnID: "provider-b",
					ProviderItemID: "answer-b", Text: "answer B",
				})
				provider.emit(ports.ChatEvent{
					Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-b", TurnState: domain.TurnStateCompleted,
				})
			}

			if got := awaitSentTexts(provider.fakeConversation, 1); !slices.Equal(got, []string{"goal C"}) {
				t.Fatalf("sent to the agent = %q, want goal C once", got)
			}
			h := &harness{st: st, ctrl: controller}
			snapshot := h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
				return slices.ContainsFunc(s.Turns, func(turn domain.ConversationTurn) bool {
					return turn.ID == "goal-b" && turn.State == domain.TurnStateCompleted
				})
			})
			if !slices.ContainsFunc(snapshot.Messages, func(message domain.ConversationMessage) bool {
				return message.Text == "answer B"
			}) {
				t.Fatalf("goal B has no answer: %+v", snapshot.Messages)
			}
		})
	}
}
