package store_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// Reports that a Stop put back go out with whatever is sent next, and never keep
// other waiting reports out of it.
func TestAClaimTakesStoppedReportsAlong(t *testing.T) {
	for name, tc := range map[string]struct {
		other domain.ReportFilterDecision // of a report that waits too; "" for none
		pause bool
		want  []string
	}{
		"alone":                  {want: []string{"stopped"}},
		"with a due report":      {other: domain.ReportFilterWake, want: []string{"other", "stopped"}},
		"with a waiting report":  {other: domain.ReportFilterRideAlong, want: []string{"other", "stopped"}},
		"with one held by pause": {other: domain.ReportFilterWake, pause: true, want: []string{"other", "stopped"}},
		"alone, after a pause":   {pause: true, want: []string{"stopped"}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s, session, conversation := seededChatConversation(t)
			lane := domain.ReportLane{ProjectID: "branches"}
			create := func(id string, at time.Time) {
				t.Helper()
				if _, err := s.CreateReport(ctx, domain.ReportRecord{
					ID: id, Message: id, SessionID: session.ID, ProjectID: "branches", CreatedAt: at, AvailableAt: at,
					DeliveryState: domain.ReportPending, RepeatCount: 1,
				}); err != nil {
					t.Fatal(err)
				}
			}
			create("stopped", testNow)
			sent, err := s.ClaimPendingReportBatch(ctx, lane, "first", testNow)
			if err != nil || len(sent) != 1 {
				t.Fatalf("claim = %+v, %v", sent, err)
			}
			appendBranchPrompt(t, s, session, conversation, "generation-root", "a", "the report")
			if _, err := s.AcknowledgeReportBatch(ctx, "branches", "first", testNow, "turn-a"); err != nil {
				t.Fatal(err)
			}
			if err := s.CancelQueuedTurns(ctx, conversation.ID, testNow, testNow, "", domain.QueueStoppedByPerson); err != nil {
				t.Fatal(err)
			}
			if due, err := s.ListPendingReports(ctx, testNow.AddDate(10, 0, 0), 10); err != nil || len(due) != 0 {
				t.Fatalf("due = %+v, %v", due, err)
			}
			if tc.other != "" {
				create("other", testNow.Add(time.Minute))
				at := testNow.Add(time.Minute)
				if tc.other == domain.ReportFilterRideAlong {
					at = domain.ReportHeldUntil
				}
				if _, err := s.SetReportFilterDecision(ctx, "other", tc.other, "", at); err != nil {
					t.Fatal(err)
				}
			}
			if tc.pause {
				if _, err := s.HoldPendingProjectReports(ctx, "branches"); err != nil {
					t.Fatal(err)
				}
			}

			got, err := s.ClaimPendingReportBatch(ctx, lane, "second", testNow.Add(time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			ids := make([]string, len(got))
			for i, report := range got {
				ids[i] = report.ID
				if report.DeliveryBatchID == sent[0].DeliveryBatchID {
					t.Fatalf("%s has the batch id of the cancelled message", report.ID)
				}
			}
			slices.Sort(ids)
			if !slices.Equal(ids, tc.want) {
				t.Fatalf("claimed %v, want %v", ids, tc.want)
			}
		})
	}
}
