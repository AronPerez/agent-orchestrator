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
		sent  bool // a wake was submitted with the stopped one, and then the service quit
		again bool // then another Stop put a second report back
		want  []string
	}{
		"alone":                                   {want: []string{"stopped"}},
		"with a due report":                       {other: domain.ReportFilterWake, want: []string{"other", "stopped"}},
		"with a waiting report":                   {other: domain.ReportFilterRideAlong, want: []string{"other", "stopped"}},
		"with one held by pause":                  {other: domain.ReportFilterWake, pause: true, want: []string{"other", "stopped"}},
		"alone, after a pause":                    {pause: true, want: []string{"stopped"}},
		"sent, with a due one":                    {sent: true, other: domain.ReportFilterWake, want: []string{"other"}},
		"sent, with a waiting one, after a pause": {sent: true, other: domain.ReportFilterRideAlong, pause: true, want: []string{"stopped"}},
		"sent, with a second Stop's":              {sent: true, again: true, want: []string{"later"}},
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
			sentBatch := ""
			if tc.sent {
				wake, err := s.ClaimPendingReportBatch(ctx, lane, "wake", testNow)
				if err != nil || len(wake) != 1 {
					t.Fatalf("claim = %+v, %v", wake, err)
				}
				for range 2 { // A retry is marked once.
					if err := s.MarkStoppedReportBatchSent(ctx, "branches", "wake"); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := s.RequeueClaimedReports(ctx); err != nil {
					t.Fatal(err)
				}
				sentBatch = wake[0].DeliveryBatchID + domain.ReportBatchSentMark
			}
			if tc.again {
				create("later", testNow)
				if _, ok, err := s.ClaimReport(ctx, "later", "later", testNow); err != nil || !ok {
					t.Fatalf("claim = %v, %v", ok, err)
				}
				appendBranchPrompt(t, s, session, conversation, "generation-root", "b", "a later report")
				if _, err := s.AcknowledgeReportBatch(ctx, "branches", "later", testNow, "turn-b"); err != nil {
					t.Fatal(err)
				}
				if err := s.CancelQueuedTurns(ctx, conversation.ID, testNow.Add(time.Hour), testNow, "", domain.QueueStoppedByPerson); err != nil {
					t.Fatal(err)
				}
				if later, _, err := s.GetReport(ctx, "later"); err != nil || later.FilterReason != domain.ReportHeldStopped {
					t.Fatalf("later = %+v, %v", later, err)
				}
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
			// Claimed now or later, it goes out under the key of the wake that was sent.
			if stopped, _, err := s.GetReport(ctx, "stopped"); err != nil || tc.sent && stopped.DeliveryBatchID != sentBatch {
				t.Fatalf("batch = %q, %v, want %q", stopped.DeliveryBatchID, err, sentBatch)
			}
		})
	}
}

// A report for a project's orchestrator names no target. Only that project's
// orchestrator lets it go.
func TestStoppedReportsOfAProjectAreDueForItsOrchestratorOnly(t *testing.T) {
	for name, tc := range map[string]struct {
		project domain.ProjectID
		kind    domain.SessionKind
		want    int
	}{
		"its orchestrator":               {"branches", domain.KindOrchestrator, 1},
		"a worker":                       {"branches", domain.KindWorker, 0},
		"another project's orchestrator": {"elsewhere", domain.KindOrchestrator, 0},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s, session, conversation := seededChatConversation(t)
			if _, err := s.CreateReport(ctx, domain.ReportRecord{
				ID: "stopped", Message: "stopped", SessionID: session.ID, ProjectID: "branches", CreatedAt: testNow, AvailableAt: testNow,
				DeliveryState: domain.ReportPending, RepeatCount: 1,
			}); err != nil {
				t.Fatal(err)
			}
			if sent, err := s.ClaimPendingReportBatch(ctx, domain.ReportLane{ProjectID: "branches"}, "first", testNow); err != nil || len(sent) != 1 {
				t.Fatalf("claim = %+v, %v", sent, err)
			}
			appendBranchPrompt(t, s, session, conversation, "generation-root", "a", "the report")
			if _, err := s.AcknowledgeReportBatch(ctx, "branches", "first", testNow, "turn-a"); err != nil {
				t.Fatal(err)
			}
			if err := s.CancelQueuedTurns(ctx, conversation.ID, testNow, testNow, "", domain.QueueStoppedByPerson); err != nil {
				t.Fatal(err)
			}
			if tc.project != "branches" {
				if err := s.UpsertProject(ctx, domain.ProjectRecord{ID: string(tc.project), Path: "/elsewhere", RegisteredAt: testNow}); err != nil {
					t.Fatal(err)
				}
			}
			receiver, err := s.CreateSession(ctx, domain.SessionRecord{
				ProjectID: tc.project, Kind: tc.kind, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
			})
			if err != nil {
				t.Fatal(err)
			}

			got, err := s.MakeStoppedReportsDue(ctx, receiver.ID, "", testNow)
			if err != nil || got != tc.want {
				t.Fatalf("made due = %d, %v, want %d", got, err, tc.want)
			}
			if due, err := s.ListPendingReports(ctx, testNow.Add(time.Hour), 10); err != nil || len(due) != tc.want {
				t.Fatalf("due = %+v, %v, want %d", due, err, tc.want)
			}
		})
	}
}
