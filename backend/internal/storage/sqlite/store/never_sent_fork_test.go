package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

// askedFor saves messages requested at a time and returns their turns.
func askedFor(t *testing.T, s *sqlite.Store, session domain.SessionRecord, conversation domain.ConversationRecord, at time.Time, texts ...string) {
	t.Helper()
	for _, text := range texts {
		created, err := s.AppendUserMessage(context.Background(), conversation.ID, session.ID, "generation-root",
			domain.ConversationMessage{ID: "message-" + text, Origin: domain.MessageOriginHuman, Text: text, ClientMessageID: text}, "turn-"+text, at)
		if err != nil || !created {
			t.Fatalf("save %s: %v, %v", text, created, err)
		}
	}
}

func requireNeverSent(t *testing.T, s *sqlite.Store, turnID string, want bool) {
	t.Helper()
	turn, err := s.TurnByID(context.Background(), turnID)
	mustNoError(t, err)
	if got, err := s.NeverSentMessages(context.Background(), []string{turnID}); err != nil || (len(got) == 1) != want {
		t.Errorf("%s (%s, %q) never sent = %v, %v, want %v", turnID, turn.State, turn.ErrorMessage, got, err, want)
	}
}

// A closed message counts as never sent only when nothing on it looks like a send.
func TestAMessageIsNeverSentOnlyWithoutAnyTraceOfASend(t *testing.T) {
	const first, second = "turn-first", "turn-second"
	take := func(ctx context.Context, s *sqlite.Store, conversation string) error {
		_, err := s.ClaimQueuedBatch(ctx, conversation, true, 0, time.Now())
		return err
	}
	for name, tc := range map[string]struct {
		before func(ctx context.Context, s *sqlite.Store, conversation string) error
		want   bool
	}{
		"both only waited": {want: true},
		"both were taken":  {before: take, want: true},
		"both were taken and put together": {before: func(ctx context.Context, s *sqlite.Store, conversation string) error {
			return errors.Join(take(ctx, s, conversation), s.RecordProviderInput(ctx, first, "first\n\nsecond"))
		}, want: true},
		"the send was tried": {before: func(ctx context.Context, s *sqlite.Store, conversation string) error {
			return errors.Join(take(ctx, s, conversation), s.MarkTurnProviderDeliveryAttempted(ctx, first))
		}},
		"one that did not wait, its send tried": {before: func(ctx context.Context, s *sqlite.Store, _ string) error {
			return errors.Join(s.MarkTurnDispatching(ctx, first), s.MarkTurnProviderDeliveryAttempted(ctx, first),
				s.MarkTurnDispatching(ctx, second), s.MarkTurnProviderDeliveryAttempted(ctx, second))
		}},
		"the agent's turn is known": {before: func(ctx context.Context, s *sqlite.Store, conversation string) error {
			return errors.Join(take(ctx, s, conversation), s.BindTurnToProvider(ctx, first, "provider-first", time.Now()))
		}},
		"both were on their way into a running turn": {before: func(ctx context.Context, s *sqlite.Store, conversation string) error {
			_, err := s.ClaimQueuedBatch(ctx, conversation, false, 0, time.Now())
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s, session, conversation := seededChatConversation(t)
			askedFor(t, s, session, conversation, time.Now(), "first", "second")
			if tc.before != nil {
				mustNoError(t, tc.before(ctx, s, conversation.ID))
			}
			requireNeverSent(t, s, first, false)
			requireNeverSent(t, s, second, false)

			mustNoError(t, s.SettleOrphanedTurns(ctx, session.ID, "", time.Now()))

			requireNeverSent(t, s, first, tc.want)
			requireNeverSent(t, s, second, tc.want)
		})
	}
}

// Each mark alone is enough to doubt it, whatever wrote it.
func TestOneTraceOfASendIsEnoughNotToCallAMessageNeverSent(t *testing.T) {
	for name, trace := range map[string]string{
		"none":                                "SELECT 1",
		"not failed":                          "UPDATE conversation_turns SET state = 'interrupted' WHERE id = 'turn-first'",
		"an attempt":                          "UPDATE conversation_turns SET provider_delivery_state = 'attempted' WHERE id = 'turn-first'",
		"the agent's turn":                    "UPDATE conversation_turns SET provider_turn_id = 'provider-first' WHERE id = 'turn-first'",
		"the text that was put together":      "UPDATE conversation_turns SET provider_input_text = 'first' WHERE id = 'turn-first'",
		"a start":                             "UPDATE conversation_turns SET started_at = requested_at WHERE id = 'turn-first'",
		"taken from the queue":                "UPDATE conversation_turns SET promotion_started_at = requested_at WHERE id = 'turn-first'",
		"sent with another":                   "UPDATE conversation_turns SET promoted_to_turn_id = 'turn-second' WHERE id = 'turn-first'",
		"no time since attempts are recorded": "DELETE FROM goose_db_version WHERE version_id = 20261118195032454",
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			s := sqlitetest.MustOpenAt(t, dir)
			seedProject(t, s, "sends")
			session, err := s.CreateSession(ctx, sampleRecord("sends"))
			mustNoError(t, err)
			conversation, err := s.CreateConversation(ctx, "conversation-sends", domain.ConversationScopeSession, "sends", session.ID, testNow)
			mustNoError(t, err)
			askedFor(t, s, session, conversation, time.Now(), "first", "second")
			mustNoError(t, s.SettleTurnByID(ctx, "turn-first", domain.TurnStateFailed, "controller ended before the turn completed", time.Now()))

			_, err = openRawDB(t, dir).Exec(trace)
			mustNoError(t, err)

			requireNeverSent(t, s, "turn-first", name == "none")
		})
	}
}

// A sender is told that its message never arrived, unless Retry has brought it.
func TestASenderIsNotToldAboutAMessageThatRetryBrought(t *testing.T) {
	for name, tc := range map[string]struct {
		retried bool
		ended   string
		told    int
	}{
		"left alone":                {told: 1},
		"retried":                   {retried: true},
		"the retry was lost too":    {retried: true, ended: domain.TurnErrorNeverDelivered, told: 1},
		"the retry failed later on": {retried: true, ended: "the agent ran into a problem"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s, session, conversation := seededChatConversation(t)
			sender, err := s.CreateSession(ctx, sampleRecord("branches"))
			mustNoError(t, err)
			closed := time.Now()
			_, err = s.AppendUserMessage(ctx, conversation.ID, session.ID, "generation-root", domain.ConversationMessage{
				ID: "message-relayed", Origin: domain.MessageOriginAutomation, Text: "please check", ClientMessageID: "relayed", SenderSessionID: string(sender.ID),
			}, "turn-relayed", closed)
			mustNoError(t, err)
			mustNoError(t, s.SettleTurnByID(ctx, "turn-relayed", domain.TurnStateFailed, domain.TurnErrorNeverDelivered, closed))
			if tc.retried {
				_, err := s.AppendRetryUserMessage(ctx, conversation.ID, session.ID, "generation-root",
					domain.ConversationMessage{ID: "message-again", Origin: domain.MessageOriginAutomation, Text: "please check", ClientMessageID: "again"},
					"turn-again", "turn-relayed", closed)
				mustNoError(t, err)
			}
			if tc.ended != "" {
				mustNoError(t, s.SettleTurnByID(ctx, "turn-again", domain.TurnStateFailed, tc.ended, closed))
			}

			toSession, err := s.ListUndeliveredMessagesOfReceiver(ctx, session.ID, closed.Add(-time.Minute))
			mustNoError(t, err)
			fromSender, err := s.ListUndeliveredMessagesOfSender(ctx, sender.ID)
			mustNoError(t, err)
			if len(toSession) != tc.told || len(fromSender) != tc.told {
				t.Fatalf("to tell = %+v and %+v, want %d of each", toSession, fromSender, tc.told)
			}
		})
	}
}

// The database got its record of attempts with an update. A message sent right
// before that looks the same as one that never left.
func TestAMessageFromBeforeAttemptsWereRecordedIsNotProvenUnsent(t *testing.T) {
	ctx := context.Background()
	s, session, conversation := seededChatConversation(t)
	askedFor(t, s, session, conversation, time.Date(2026, 11, 18, 19, 0, 0, 0, time.UTC), "old")
	mustNoError(t, s.SettleTurnByID(ctx, "turn-old", domain.TurnStateFailed, "controller ended before the turn completed", time.Now()))
	askedFor(t, s, session, conversation, time.Now(), "new")
	mustNoError(t, s.SettleTurnByID(ctx, "turn-new", domain.TurnStateFailed, "controller ended before the turn completed", time.Now()))

	requireNeverSent(t, s, "turn-old", false)
	requireNeverSent(t, s, "turn-new", true)
}

// The agent kept running, so a message of the group that is left waiting for even
// a moment could go out by itself and then once more with Retry.
func TestClosingATakenMessageClosesItsGroupInTheSameWrite(t *testing.T) {
	for name, tried := range map[string]bool{"never sent": false, "the send was tried": true} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s, session, conversation := seededChatConversation(t)
			askedFor(t, s, session, conversation, time.Now(), "first", "second", "third")
			_, err := s.ClaimQueuedBatch(ctx, conversation.ID, true, 2, time.Now())
			mustNoError(t, err)
			if tried {
				mustNoError(t, s.MarkTurnProviderDeliveryAttempted(ctx, "turn-first"))
			}

			mustNoError(t, s.SettleUnboundRunningTurn(ctx, conversation.ID, session.ID, "turn-first", time.Now()))

			for turnID, want := range map[string]string{
				"turn-first":  "provider delivery unconfirmed after reconnect",
				"turn-second": "queued delivery outcome is uncertain after controller reconnect",
			} {
				turn, err := s.TurnByID(ctx, turnID)
				mustNoError(t, err)
				if turn.State != domain.TurnStateFailed || turn.ErrorMessage != want {
					t.Errorf("%s = %s %q, want it failed with %q", turnID, turn.State, turn.ErrorMessage, want)
				}
				requireNeverSent(t, s, turnID, !tried)
			}
			if next, err := s.NextQueuedTurn(ctx, conversation.ID); err != nil || next.TurnID != "turn-third" {
				t.Errorf("next in the queue = %q, %v, want the message that was not taken", next.TurnID, err)
			}
		})
	}
}

// Quitting the app interrupts a message instead of failing it. Retry never sends
// that one, so it keeps the record of what was about to go out.
func TestQuittingKeepsTheRecordOfAMessageThatWasTaken(t *testing.T) {
	for name, quit := range map[string]bool{"the app quit": true, "the agent ended": false} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s, session, conversation := seededChatConversation(t)
			askedFor(t, s, session, conversation, time.Now(), "first", "second")
			_, err := s.ClaimQueuedBatch(ctx, conversation.ID, true, 0, time.Now())
			mustNoError(t, err)
			mustNoError(t, s.RecordProviderInput(ctx, "turn-first", "first\n\nsecond"))

			settle := s.CleanupOwnedControllerWorkAfterExit
			if quit {
				settle = s.CleanupOwnedControllerWorkForQuit
			}
			_, err = settle(ctx, session.ID, conversation.ID, "generation-root", time.Now())
			mustNoError(t, err)

			wantState, wantInput := domain.TurnStateFailed, ""
			if quit {
				wantState, wantInput = domain.TurnStateInterrupted, "first\n\nsecond"
			}
			turn, err := s.TurnByID(ctx, "turn-first")
			mustNoError(t, err)
			if turn.State != wantState || turn.ProviderInputText != wantInput {
				t.Errorf("the message is %s with %q, want %s with %q", turn.State, turn.ProviderInputText, wantState, wantInput)
			}
		})
	}
}
