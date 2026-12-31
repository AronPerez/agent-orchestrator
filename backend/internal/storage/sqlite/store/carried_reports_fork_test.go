package store_test

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

// A report waits again after a restart, and the message it was saved with is in
// the chat. What became of that message decides whether the report still has to
// be delivered.
func TestAReportCountsAsDeliveredByItsMessage(t *testing.T) {
	ctx := context.Background()
	type chat struct {
		*testing.T
		s            *sqlite.Store
		session      domain.SessionID
		conversation string
	}
	must := func(c chat, err error) {
		c.Helper()
		if err != nil {
			c.Fatal(err)
		}
	}
	claimed := func(dispatch bool) func(chat) {
		return func(c chat) {
			_, err := c.s.ClaimQueuedBatch(ctx, c.conversation, dispatch, 0, testNow)
			must(c, err)
		}
	}
	beingSent, reserved := claimed(true), claimed(false)
	tried := func(c chat) { must(c, c.s.MarkTurnProviderDeliveryAttempted(ctx, "turn-a")) }
	bound := func(c chat) { must(c, c.s.BindTurnToProvider(ctx, "turn-a", "provider-a", testNow)) }
	halfBound := func(c chat) {
		must(c, c.s.ExecForTest(ctx, `UPDATE conversation_turns SET provider_turn_id = 'provider-a', started_at = ? WHERE id = 'turn-a'`, testNow))
	}
	accepted := func(c chat) { must(c, c.s.MarkTurnProviderDeliveryAccepted(ctx, "turn-a")) }
	unanswered := func(c chat) { tried(c); bound(c) }
	started := func(c chat) { unanswered(c); accepted(c) }
	batchAccepted := func(c chat) {
		must(c, c.s.MarkQueuedBatchStarted(ctx, c.conversation, []string{"turn-a"}, testNow))
	}
	// The message joins another turn: sent along with it, or steered into it.
	joined := func(steer string, answered bool) func(chat) {
		return func(c chat) {
			_, err := c.s.AppendUserMessage(ctx, c.conversation, c.session, "generation-root", domain.ConversationMessage{
				ID: "message-b", Origin: domain.MessageOriginHuman, Text: "the other message", ClientMessageID: "client-b",
			}, "turn-b", testNow)
			must(c, err)
			must(c, c.s.MarkTurnProviderDeliveryAttempted(ctx, "turn-b"))
			must(c, c.s.BindTurnToProvider(ctx, "turn-b", "provider-b", testNow))
			if answered {
				must(c, c.s.MarkTurnProviderDeliveryAccepted(ctx, "turn-b"))
			}
			reserved(c)
			must(c, c.s.CompleteQueuedBatch(ctx, c.conversation, []string{"turn-a"}, "provider-b", steer, testNow))
		}
	}
	otherSettled := func(state domain.TurnState, message string) func(chat) {
		return func(c chat) { must(c, c.s.SettleTurnByID(ctx, "turn-b", state, message, testNow)) }
	}
	rolledBack := func(turnID string) func(chat) {
		return func(c chat) {
			n, err := c.s.RollbackTurns(ctx, c.conversation, turnID, testNow)
			must(c, err)
			if n == 0 {
				c.Fatal("nothing was rolled back")
			}
		}
	}
	quit := func(c chat) {
		if owned, err := c.s.CleanupOwnedControllerWorkForQuit(ctx, c.session, c.conversation, "generation-root", testNow); err != nil || !owned {
			c.Fatalf("quit = %v, %v", owned, err)
		}
	}
	settled := func(state domain.TurnState, message string) func(chat) {
		return func(c chat) { must(c, c.s.SettleTurnByID(ctx, "turn-a", state, message, testNow)) }
	}
	for name, tc := range map[string]struct {
		message []func(chat)
		counts  bool
	}{
		"waiting in the queue": {counts: true},
		"running":              {message: []func(chat){started}, counts: true},
		"completed":            {message: []func(chat){started, settled(domain.TurnStateCompleted, "")}, counts: true},
		"unknown outcome":      {message: []func(chat){started, settled(domain.TurnStateRecovered, "")}, counts: true},
		"interrupted":          {message: []func(chat){started, settled(domain.TurnStateInterrupted, "")}, counts: true},
		"answered, then quit":  {message: []func(chat){beingSent, started, quit}, counts: true},

		"marked to be sent":              {message: []func(chat){beingSent}},
		"tried":                          {message: []func(chat){beingSent, tried}},
		"half prepared":                  {message: []func(chat){halfBound}},
		"prepared, not sent":             {message: []func(chat){beingSent, bound}},
		"tried, no answer":               {message: []func(chat){beingSent, unanswered}},
		"interrupted without an answer":  {message: []func(chat){beingSent, unanswered, settled(domain.TurnStateInterrupted, "")}},
		"unknown without an answer":      {message: []func(chat){beingSent, unanswered, settled(domain.TurnStateRecovered, "")}},
		"in a batch, not sent":           {message: []func(chat){reserved}},
		"in a batch the agent just took": {message: []func(chat){reserved, batchAccepted}},
		"marked, then quit":              {message: []func(chat){beingSent, quit}},
		"prepared, then quit":            {message: []func(chat){beingSent, bound, quit}},
		"tried, then quit":               {message: []func(chat){beingSent, unanswered, quit}},
		"in a batch, then quit":          {message: []func(chat){reserved, quit}},
		"batch just taken, then quit":    {message: []func(chat){reserved, batchAccepted, quit}},
		"interrupted in the queue":       {message: []func(chat){settled(domain.TurnStateInterrupted, "")}},
		"failed":                         {message: []func(chat){started, settled(domain.TurnStateFailed, "model error")}},
		"never delivered":                {message: []func(chat){settled(domain.TurnStateFailed, domain.TurnErrorNeverDelivered)}},
		"deleted": {message: []func(chat){func(c chat) {
			must(c, c.s.CancelQueuedTurnByID(ctx, c.conversation, "turn-a", testNow))
		}}},
		"rolled back": {message: []func(chat){started, settled(domain.TurnStateCompleted, ""), rolledBack("turn-a")}},

		"sent along":                   {message: []func(chat){joined("", true)}, counts: true},
		"sent along, completed":        {message: []func(chat){joined("", true), otherSettled(domain.TurnStateCompleted, "")}, counts: true},
		"sent along, no answer":        {message: []func(chat){joined("", false)}},
		"sent along, failed":           {message: []func(chat){joined("", true), otherSettled(domain.TurnStateFailed, "model error")}},
		"sent along, rolled back":      {message: []func(chat){joined("", true), otherSettled(domain.TurnStateCompleted, ""), rolledBack("turn-b")}},
		"steered into a turn":          {message: []func(chat){joined("steer-1", true)}, counts: true},
		"steered in, no answer so far": {message: []func(chat){joined("steer-1", false)}},
	} {
		t.Run(name, func(t *testing.T) {
			s, session, conversation := seededChatConversation(t)
			c := chat{t, s, session.ID, conversation.ID}
			lane := domain.ReportLane{ProjectID: "branches"}
			for _, id := range []string{"carried", "later"} {
				if _, err := s.CreateReport(ctx, domain.ReportRecord{
					ID: id, Message: id, SessionID: session.ID, ProjectID: "branches", CreatedAt: testNow, AvailableAt: testNow,
					DeliveryState: domain.ReportPending, RepeatCount: 1,
				}); err != nil {
					t.Fatal(err)
				}
				if id == "later" {
					continue
				}
				if _, err := s.ClaimPendingReportBatch(ctx, lane, "claim", testNow); err != nil {
					t.Fatal(err)
				}
				if _, err := s.AppendUserMessage(ctx, conversation.ID, session.ID, "generation-root", domain.ConversationMessage{
					ID: "message-a", Origin: domain.MessageOriginAutomation, Text: "the report", ClientMessageID: "client-a", ReportClaimToken: "claim",
				}, "turn-a", testNow); err != nil {
					t.Fatal(err)
				}
				if n, err := s.RequeueClaimedReports(ctx); err != nil || n != 1 {
					t.Fatalf("recovered %d reports, %v", n, err)
				}
			}
			for _, step := range tc.message {
				step(c)
			}

			carried, err := s.CarriedReports(ctx, lane)
			if err != nil {
				t.Fatal(err)
			}
			if n, err := s.AcknowledgeCarriedReports(ctx, lane, "turn-a", testNow); err != nil || n != len(carried) {
				t.Fatalf("counted %d reports of %+v, %v", n, carried, err)
			}
			if !tc.counts {
				if len(carried) != 0 {
					t.Fatalf("counted %+v", carried)
				}
			} else if len(carried) != 1 || carried[0].TurnID != "turn-a" || carried[0].SessionID != session.ID ||
				carried[0].ClientMessageID != "client-a" || !carried[0].SavedAt.Equal(testNow) ||
				len(carried[0].Reports) != 1 || carried[0].Reports[0].ID != "carried" {
				t.Fatalf("counted %+v", carried)
			}
			for id, delivered := range map[string]bool{"carried": tc.counts, "later": false} {
				want, turnID := domain.ReportPending, ""
				if delivered {
					want, turnID = domain.ReportAcknowledged, "turn-a"
				}
				report, found, err := s.GetReport(ctx, id)
				if err != nil || !found || report.DeliveryState != want || report.DeliveredTurnID != turnID {
					t.Fatalf("report %s = %s in %q, want %s in %q (found %v, %v)", id, report.DeliveryState, report.DeliveredTurnID, want, turnID, found, err)
				}
			}
		})
	}
}
