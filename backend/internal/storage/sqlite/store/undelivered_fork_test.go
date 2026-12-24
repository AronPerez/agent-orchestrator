package store_test

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

// Closing a session's work must tell a message the agent never received from one
// it may have received, and must not lose the worker reports the former carried.
func TestClosingSessionWorkMarksNeverDeliveredMessages(t *testing.T) {
	const midTurn = "controller ended before the turn completed"
	const refusal = "You've hit your session limit · resets 12pm (Asia/Calcutta)"
	closers := map[string]func(context.Context, *sqlite.Store, domain.SessionID, string) error{
		"restart": func(ctx context.Context, s *sqlite.Store, session domain.SessionID, conversation string) error {
			return s.SettleOrphanedTurns(ctx, session, conversation, testNow)
		},
		"controller exit": func(ctx context.Context, s *sqlite.Store, session domain.SessionID, conversation string) error {
			_, err := s.CleanupOwnedControllerWork(ctx, session, conversation, "generation-root", true, testNow)
			return err
		},
	}
	for name, closeWork := range closers {
		for _, held := range []bool{false, true} {
			t.Run(name+map[bool]string{true: " with a held queue"}[held], func(t *testing.T) {
				ctx := context.Background()
				s, session, conversation := seededChatConversation(t)
				for _, suffix := range []string{"running", "accepted", "waiting"} {
					appendBranchPrompt(t, s, session, conversation, "generation-root", suffix, suffix+" text")
					if suffix == "running" {
						mustNoError(t, s.BindTurnToProvider(ctx, "turn-running", "provider-running", testNow))
					}
				}
				mustNoError(t, s.MarkTurnProviderDeliveryAttempted(ctx, "turn-accepted"))
				project := domain.ReportLane{ProjectID: "branches"}
				batches := map[string]string{}
				for _, suffix := range []string{"waiting", "accepted"} {
					_, err := s.CreateReport(ctx, domain.ReportRecord{
						ID: "report-" + suffix, SessionID: session.ID, ProjectID: "branches", Message: suffix,
						CreatedAt: testNow, DeliveryState: domain.ReportPending, AvailableAt: testNow, RepeatCount: 1,
					})
					mustNoError(t, err)
					claimed, err := s.ClaimPendingReportBatch(ctx, project, "token-"+suffix, testNow)
					mustNoError(t, err)
					if len(claimed) != 1 {
						t.Fatalf("claimed = %+v, want the %s report alone", claimed, suffix)
					}
					batches[suffix] = claimed[0].DeliveryBatchID
					_, err = s.AcknowledgeReportBatch(ctx, "branches", "token-"+suffix, testNow, "turn-"+suffix)
					mustNoError(t, err)
				}
				if held {
					mustNoError(t, s.SettleTurnByID(ctx, "turn-running", domain.TurnStateFailed, refusal, testNow))
				}

				mustNoError(t, closeWork(ctx, s, session.ID, conversation.ID))

				waiting, err := s.TurnByID(ctx, "turn-waiting")
				mustNoError(t, err)
				report, _, err := s.GetReport(ctx, "report-waiting")
				mustNoError(t, err)
				if held {
					if waiting.State != domain.TurnStateQueued || report.DeliveryState != domain.ReportAcknowledged {
						t.Fatalf("held message = %s, report = %s; want both left alone", waiting.State, report.DeliveryState)
					}
					return
				}
				if waiting.State != domain.TurnStateFailed || waiting.ErrorMessage != domain.TurnErrorNeverDelivered {
					t.Fatalf("waiting turn = %s %q, want failed as never delivered", waiting.State, waiting.ErrorMessage)
				}
				for _, turnID := range []string{"turn-running", "turn-accepted"} {
					turn, err := s.TurnByID(ctx, turnID)
					mustNoError(t, err)
					if turn.ErrorMessage != midTurn {
						t.Errorf("%s error = %q, want %q", turnID, turn.ErrorMessage, midTurn)
					}
				}
				accepted, _, err := s.GetReport(ctx, "report-accepted")
				mustNoError(t, err)
				if accepted.DeliveryState != domain.ReportAcknowledged {
					t.Errorf("report of a possibly delivered message = %s, want acknowledged", accepted.DeliveryState)
				}
				if report.DeliveryState != domain.ReportPending || report.DeliveredTurnID != "" {
					t.Fatalf("report of the closed message = %s on %q, want pending again", report.DeliveryState, report.DeliveredTurnID)
				}
				again, err := s.ClaimPendingReportBatch(ctx, project, "token-again", testNow)
				mustNoError(t, err)
				// The batch id keys the send: reusing it would hand back the closed message.
				if len(again) != 1 || again[0].ID != "report-waiting" || again[0].DeliveryBatchID == batches["waiting"] {
					t.Fatalf("redelivery = %+v, want the report under a new batch id", again)
				}
			})
		}
	}
}
