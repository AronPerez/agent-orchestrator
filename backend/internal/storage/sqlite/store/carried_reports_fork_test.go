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
		conversation string
	}
	must := func(c chat, err error) {
		c.Helper()
		if err != nil {
			c.Fatal(err)
		}
	}
	started := func(c chat) { must(c, c.s.BindTurnToProvider(ctx, "turn-a", "provider-a", testNow)) }
	settled := func(state domain.TurnState, message string) func(chat) {
		return func(c chat) { must(c, c.s.SettleTurnByID(ctx, "turn-a", state, message, testNow)) }
	}
	for name, tc := range map[string]struct {
		message []func(chat)
		counts  bool
	}{
		"waiting in the queue":     {counts: true},
		"running":                  {message: []func(chat){started}, counts: true},
		"completed":                {message: []func(chat){started, settled(domain.TurnStateCompleted, "")}, counts: true},
		"unknown outcome":          {message: []func(chat){started, settled(domain.TurnStateRecovered, "")}, counts: true},
		"interrupted":              {message: []func(chat){started, settled(domain.TurnStateInterrupted, "")}, counts: true},
		"interrupted in the queue": {message: []func(chat){settled(domain.TurnStateInterrupted, "")}},
		"failed":                   {message: []func(chat){started, settled(domain.TurnStateFailed, "model error")}},
		"never delivered":          {message: []func(chat){settled(domain.TurnStateFailed, domain.TurnErrorNeverDelivered)}},
		"deleted": {message: []func(chat){func(c chat) {
			must(c, c.s.CancelQueuedTurnByID(ctx, c.conversation, "turn-a", testNow))
		}}},
		"rolled back": {message: []func(chat){started, settled(domain.TurnStateCompleted, ""), func(c chat) {
			_, err := c.s.RollbackTurns(ctx, c.conversation, "turn-a", testNow)
			must(c, err)
		}}},
	} {
		t.Run(name, func(t *testing.T) {
			s, session, conversation := seededChatConversation(t)
			c := chat{t, s, conversation.ID}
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

			carried, err := s.AcknowledgeCarriedReports(ctx, lane, testNow)
			if err != nil {
				t.Fatal(err)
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
