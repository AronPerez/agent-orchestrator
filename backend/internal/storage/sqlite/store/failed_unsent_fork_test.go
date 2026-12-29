package store_test

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

// A message that fails while it still waits gives its one-time notes back. Once a
// send was tried the agent may have it, so they stay given.
func TestFailingAMessageReturnsItsNotesOnlyWhenItWasNeverSent(t *testing.T) {
	const turnID = "turn-first"
	for name, tc := range map[string]struct {
		before    func(ctx context.Context, s *sqlite.Store, conversation string) error
		toldAfter bool // the notes are marked given only after the message failed
		want      bool
	}{
		"still waiting":                         {want: true},
		"still waiting, marked given afterward": {toldAfter: true, want: true},
		"a send was tried": {before: func(ctx context.Context, s *sqlite.Store, _ string) error {
			return s.MarkTurnProviderDeliveryAttempted(ctx, turnID)
		}},
		"being sent into the running turn": {before: func(ctx context.Context, s *sqlite.Store, conversation string) error {
			_, err := s.ReserveQueuedTurnForPromotion(ctx, conversation, turnID, testNow)
			return err
		}},
		"running": {before: func(ctx context.Context, s *sqlite.Store, _ string) error {
			return s.MarkTurnDispatching(ctx, turnID)
		}},
		"failed before": {before: func(ctx context.Context, s *sqlite.Store, _ string) error {
			return s.SettleTurnByID(ctx, turnID, domain.TurnStateFailed, "connection reset", testNow)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s, session, conversation := seededChatConversation(t)
			appendBranchPrompt(t, s, session, conversation, "generation-root", "first", "first try")
			reply := domain.BotMention{
				OriginSessionID: session.ID, OriginProjectID: "branches", ClientMessageID: "mention", OriginName: "Ada",
				TargetProjectID: "branches", TargetSessionID: session.ID, TargetName: "Bo", CreatedAt: testNow,
			}
			_, err := s.InsertBotMention(ctx, reply)
			mustNoError(t, err)
			mustNoError(t, s.SettleBotMention(ctx, reply, domain.BotMentionReplied, "done"))
			var dropped []string
			s.OnQueuedNotesDropped(func(turnID, movedTo string) { dropped = append(dropped, turnID+">"+movedTo) })
			if tc.before != nil {
				mustNoError(t, tc.before(ctx, s, conversation.ID))
			}
			if !tc.toldAfter {
				mustNoError(t, s.MarkBotReplyShared(ctx, reply, turnID))
			}

			mustNoError(t, s.FailUnsentTurn(ctx, turnID, "could not wake the agent", testNow))

			if tc.toldAfter {
				mustNoError(t, s.MarkBotReplyShared(ctx, reply, turnID))
			}
			turn, err := s.TurnByID(ctx, turnID)
			mustNoError(t, err)
			if turn.State != domain.TurnStateFailed || turn.ErrorMessage != "could not wake the agent" {
				t.Errorf("turn = %s %q, want it failed with the reason", turn.State, turn.ErrorMessage)
			}
			owed, err := s.UnsharedBotReplies(ctx, "branches")
			mustNoError(t, err)
			if (len(owed) == 1) != tc.want || (len(dropped) == 1 && dropped[0] == turnID+">") != tc.want {
				t.Errorf("owed replies %d, dropped %q, want the notes back: %v", len(owed), dropped, tc.want)
			}
		})
	}
}
