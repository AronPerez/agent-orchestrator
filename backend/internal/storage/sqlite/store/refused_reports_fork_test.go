package store_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

// carriedReport queues a message named turn-<suffix> that carries report-<suffix>.
func carriedReport(t *testing.T, s *sqlite.Store, session domain.SessionRecord, conversation domain.ConversationRecord, suffix string) {
	t.Helper()
	ctx := context.Background()
	_, err := s.CreateReport(ctx, domain.ReportRecord{
		ID: "report-" + suffix, Message: suffix, SessionID: session.ID, ProjectID: "branches", TargetSessionID: session.ID, CreatedAt: testNow, AvailableAt: testNow,
		DeliveryState: domain.ReportPending, RepeatCount: 1,
	})
	mustNoError(t, err)
	claimed, err := s.ClaimPendingReportBatch(ctx, domain.ReportLane{ProjectID: "branches", Target: session.ID}, "token-"+suffix, testNow)
	mustNoError(t, err)
	if len(claimed) != 1 {
		t.Fatalf("claimed %+v, want the report of %s alone", claimed, suffix)
	}
	appendBranchPrompt(t, s, session, conversation, "generation-root", suffix, suffix)
	_, err = s.AcknowledgeReportBatch(ctx, "branches", "token-"+suffix, testNow, "turn-"+suffix)
	mustNoError(t, err)
}

// refused fails a message its agent refused.
func refused(ctx context.Context, s *sqlite.Store, turnID string) error {
	_, err := s.FailRefusedBatch(ctx, turnID, "not now", nil, "", []string{turnID}, testNow)
	return err
}

// A refused batch fails and gives its reports back together or not at all. Only
// the messages it names give theirs back.
func TestARefusedBatchFailsAndGivesItsReportsBackInOneWrite(t *testing.T) {
	ctx := context.Background()
	s, session, conversation := seededChatConversation(t)
	for _, suffix := range []string{"first", "second", "third"} {
		carriedReport(t, s, session, conversation, suffix)
	}
	turns := []string{"turn-first", "turn-second", "turn-third"}
	if batch, err := s.ClaimQueuedBatch(ctx, conversation.ID, true, 0, testNow); err != nil || len(batch) != len(turns) {
		t.Fatalf("took %d messages, %v", len(batch), err)
	}
	check := func(when string, failed bool, back map[string]bool) {
		t.Helper()
		for _, turnID := range turns {
			turn, err := s.TurnByID(ctx, turnID)
			mustNoError(t, err)
			if got := turn.State == domain.TurnStateFailed; got != failed {
				t.Errorf("%s: %s failed = %v, want %v", when, turnID, got, failed)
			}
			report, _, err := s.GetReport(ctx, "report-"+strings.TrimPrefix(turnID, "turn-"))
			mustNoError(t, err)
			if got := report.DeliveryState == domain.ReportPending; got != back[turnID] {
				t.Errorf("%s: the report of %s is back = %v, want %v", when, turnID, got, back[turnID])
			}
		}
	}
	fail := func(ctx context.Context) ([]string, error) {
		return s.FailRefusedBatch(ctx, turns[0], "not now", turns[1:], "not now either", turns[:2], testNow)
	}

	cancelled, cancel := context.WithCancel(ctx)
	s.OnMessagesUndelivered(func(domain.SessionID, time.Time) { cancel() }) // After the reports went back, before the commit.
	appendBranchPrompt(t, s, session, conversation, "generation-root", "waits", "waits")
	if gave, err := fail(cancelled); err == nil || len(gave) != 0 {
		t.Fatalf("gave back %v, %v, want the write to fail", gave, err)
	}
	check("the write failed", false, nil)

	s.OnMessagesUndelivered(nil)
	gave, err := fail(ctx)
	if err != nil || !slices.Equal(gave, turns[:2]) {
		t.Fatalf("gave back %v, %v, want %v", gave, err, turns[:2])
	}
	check("refused", true, map[string]bool{"turn-first": true, "turn-second": true})
}

// A message that failed before the agent got any of it gives its report back. The
// report starts nothing by itself, unless a message of the person's still waits
// that it can follow.
func TestAMessageTheAgentNeverGotGivesItsReportBack(t *testing.T) {
	const turnID = "turn-first"
	fails := map[string]func(context.Context, *sqlite.Store, string) error{
		"refused": func(ctx context.Context, s *sqlite.Store, conversation string) error {
			if _, err := s.ClaimQueuedBatch(ctx, conversation, true, 1, testNow); err != nil {
				return err
			}
			if err := s.MarkTurnProviderDeliveryAttempted(ctx, turnID); err != nil {
				return err
			}
			return refused(ctx, s, turnID)
		},
		"failed unsent": func(ctx context.Context, s *sqlite.Store, _ string) error {
			return s.FailUnsentTurn(ctx, turnID, "could not wake the agent", testNow)
		},
	}
	for name, fail := range fails {
		for behind, followed := range map[string]bool{"nothing waits behind it": false, "a message of the person's waits": true} {
			t.Run(name+", "+behind, func(t *testing.T) {
				ctx := context.Background()
				s, session, conversation := seededChatConversation(t)
				carriedReport(t, s, session, conversation, "first")
				first, _, err := s.GetReport(ctx, "report-first")
				mustNoError(t, err)
				if followed {
					appendBranchPrompt(t, s, session, conversation, "generation-root", "second", "second")
				}
				woken := 0
				s.OnMessagesUndelivered(func(domain.SessionID, time.Time) { woken++ })

				mustNoError(t, fail(ctx, s, conversation.ID))

				got, _, err := s.GetReport(ctx, "report-first")
				mustNoError(t, err)
				at, wakes := domain.ReportHeldUntil, 0
				if followed {
					at, wakes = testNow, 1
				}
				if got.DeliveryState != domain.ReportPending || got.DeliveredTurnID != "" || got.FilterReason != domain.ReportHeldStopped {
					t.Fatalf("report = %s in turn %q, %q, want it back", got.DeliveryState, got.DeliveredTurnID, got.FilterReason)
				}
				if !followed && !got.AvailableAt.Equal(at) || followed && got.AvailableAt.Equal(domain.ReportHeldUntil) || woken != wakes {
					t.Fatalf("due at %s and %d wakes, want %s and %d", got.AvailableAt, woken, at, wakes)
				}
				if got.DeliveryBatchID == first.DeliveryBatchID {
					t.Fatalf("the report kept the batch %q of the failed message", got.DeliveryBatchID)
				}
				if !followed {
					// The send of the failed message can finish after that.
					if due, err := s.MakeStoppedReportsDue(ctx, session.ID, turnID, testNow); err != nil || due != 0 {
						t.Fatalf("%d reports follow the failed message, %v", due, err)
					}
					return
				}

				// That message fails too, so there is nothing left to follow.
				mustNoError(t, s.FailUnsentTurn(ctx, "turn-second", "could not wake the agent", testNow))
				if got, _, err = s.GetReport(ctx, "report-first"); err != nil || !got.AvailableAt.Equal(domain.ReportHeldUntil) {
					t.Fatalf("due at %s, %v, want it held", got.AvailableAt, err)
				}
			})
		}
	}
}

// reviewerChat is the chat of a reviewer of session's work, with one message waiting.
func reviewerChat(t *testing.T, s *sqlite.Store, session domain.SessionRecord) string {
	t.Helper()
	ctx := context.Background()
	review := domain.Review{ID: "review", SessionID: session.ID, ProjectID: session.ProjectID, Harness: domain.ReviewerCodex, CreatedAt: testNow, UpdatedAt: testNow}
	mustNoError(t, s.UpsertReview(ctx, review))
	reviewer, err := s.CreateReviewConversation(ctx, "conversation-review", review.ID, session.ProjectID, session.ID, testNow)
	mustNoError(t, err)
	if ok, err := s.ClaimReviewChatController(ctx, review.ID, "provider", "generation-review", testNow); err != nil || !ok {
		t.Fatalf("claim: %v, %v", ok, err)
	}
	if ok, err := s.AppendReviewUserMessage(ctx, reviewer.ID, session.ID, review.ID, "generation-review",
		domain.ConversationMessage{ID: "message-review", Origin: domain.MessageOriginHuman, Text: "look again"}, "turn-review", testNow); err != nil || !ok {
		t.Fatalf("append: %v, %v", ok, err)
	}
	return reviewer.ID
}

// A reviewer's chat belongs to the worker it reviews, but is sent no reports. A
// message that fails there leaves the worker's own reports as they are.
func TestAMessageThatFailsInAReviewersChatLeavesTheWorkersReports(t *testing.T) {
	for name, fail := range map[string]func(context.Context, *sqlite.Store, string) error{
		"refused": func(ctx context.Context, s *sqlite.Store, conversation string) error {
			if _, err := s.ClaimQueuedBatch(ctx, conversation, true, 1, testNow); err != nil {
				return err
			}
			return refused(ctx, s, "turn-review")
		},
		"failed unsent": func(ctx context.Context, s *sqlite.Store, _ string) error {
			return s.FailUnsentTurn(ctx, "turn-review", "could not wake the agent", testNow)
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s, session, conversation := seededChatConversation(t)
			carriedReport(t, s, session, conversation, "first")
			mustNoError(t, s.FailUnsentTurn(ctx, "turn-first", "could not wake the agent", testNow))
			// It follows a message that was just sent in the worker's chat.
			if due, err := s.MakeStoppedReportsDue(ctx, session.ID, "", testNow); err != nil || due != 1 {
				t.Fatalf("%d reports are due, %v", due, err)
			}

			mustNoError(t, fail(ctx, s, reviewerChat(t, s, session)))

			if got, _, err := s.GetReport(ctx, "report-first"); err != nil || !got.AvailableAt.Equal(testNow) {
				t.Fatalf("the worker's report is due at %s, %v, want %s as before", got.AvailableAt, err, testNow)
			}
		})
	}
}

// A service that stops right after it took messages from the queue has not asked
// the agent yet. Only then are their reports sent again: once a send was tried, or
// the agent's turn is known, the agent may have them.
func TestReportsOfMessagesTakenButNotSentAreDueAgainAfterAStop(t *testing.T) {
	take := func(ctx context.Context, s *sqlite.Store, conversation string) error {
		_, err := s.ClaimQueuedBatch(ctx, conversation, true, 0, testNow)
		return err
	}
	taken := map[string]struct {
		before func(context.Context, *sqlite.Store, string) error
		back   bool
	}{
		"the agent was not asked": {before: take, back: true},
		"the send was tried": {before: func(ctx context.Context, s *sqlite.Store, conversation string) error {
			if err := take(ctx, s, conversation); err != nil {
				return err
			}
			return s.MarkTurnProviderDeliveryAttempted(ctx, "turn-first")
		}},
		"the agent's turn is known, its start not tried": {before: func(ctx context.Context, s *sqlite.Store, conversation string) error {
			if err := take(ctx, s, conversation); err != nil {
				return err
			}
			return s.BindTurnToProvider(ctx, "turn-first", "provider-first", testNow)
		}},
		"taken for a message that is not saved": {before: func(ctx context.Context, s *sqlite.Store, conversation string) error {
			_, err := s.ClaimQueuedBatch(ctx, conversation, false, 0, testNow)
			return err
		}},
	}
	stops := map[string]func(context.Context, *sqlite.Store, domain.SessionID, string) error{
		"the agent is gone": func(ctx context.Context, s *sqlite.Store, session domain.SessionID, conversation string) error {
			return s.SettleOrphanedTurns(ctx, session, conversation, testNow)
		},
		"the agent's process ended": func(ctx context.Context, s *sqlite.Store, session domain.SessionID, conversation string) error {
			_, err := s.CleanupOwnedControllerWork(ctx, session, conversation, "generation-root", true, testNow)
			return err
		},
		"the app quit": func(ctx context.Context, s *sqlite.Store, session domain.SessionID, conversation string) error {
			_, err := s.CleanupOwnedControllerWorkForQuit(ctx, session, conversation, "generation-root", testNow)
			return err
		},
		"the agent kept running": func(ctx context.Context, s *sqlite.Store, session domain.SessionID, conversation string) error {
			if err := s.SettleUnboundRunningTurn(ctx, conversation, session, "turn-first", testNow); err != nil {
				return err
			}
			return s.FailReservedQueuedBatch(ctx, conversation, testNow)
		},
	}
	for name, tc := range taken {
		for how, stop := range stops {
			t.Run(name+", "+how, func(t *testing.T) {
				ctx := context.Background()
				s, session, conversation := seededChatConversation(t)
				for _, suffix := range []string{"first", "second"} {
					carriedReport(t, s, session, conversation, suffix)
				}
				mustNoError(t, tc.before(ctx, s, conversation.ID))
				woken := 0
				s.OnMessagesUndelivered(func(domain.SessionID, time.Time) { woken++ })

				mustNoError(t, stop(ctx, s, session.ID, conversation.ID))

				for _, suffix := range []string{"first", "second"} {
					got, _, err := s.GetReport(ctx, "report-"+suffix)
					mustNoError(t, err)
					want := domain.ReportAcknowledged
					if tc.back {
						want = domain.ReportPending
					}
					if got.DeliveryState != want || tc.back && !got.AvailableAt.Equal(testNow) {
						t.Errorf("report of the %s message = %s, due at %s, want %s", suffix, got.DeliveryState, got.AvailableAt, want)
					}
					turn, err := s.TurnByID(ctx, "turn-"+suffix)
					mustNoError(t, err)
					if turn.ErrorMessage == domain.TurnErrorNeverDelivered {
						t.Errorf("the %s message shows %q", suffix, turn.ErrorMessage)
					}
				}
				if (woken > 0) != tc.back {
					t.Errorf("%d wakes, want the reports to come by themselves: %v", woken, tc.back)
				}
			})
		}
	}
}

// After a restart, each chat whose agent kept running closes the turn whose send
// is unknown. That touches no other chat of the same worker: one that is sending a
// batch right then still sends it, so its reports must not be due as well.
func TestClosingAnUnknownSendLeavesOtherBatchesTheirReports(t *testing.T) {
	for name, tc := range map[string]struct {
		turn     string
		reviewer bool // looked for in the reviewer's chat, not the worker's
		back     bool
	}{
		"of its reviewer":     {turn: "turn-review", reviewer: true},
		"that is not there":   {turn: "turn-missing"},
		"of another chat":     {turn: "turn-first", reviewer: true},
		"that only waits":     {turn: "turn-second"},
		"of the batch itself": {turn: "turn-first", back: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s, session, conversation := seededChatConversation(t)
			for _, suffix := range []string{"first", "second"} {
				carriedReport(t, s, session, conversation, suffix)
			}
			if batch, err := s.ClaimQueuedBatch(ctx, conversation.ID, true, 0, testNow); err != nil || len(batch) != 2 {
				t.Fatalf("took %d messages, %v", len(batch), err)
			}
			reviewer := reviewerChat(t, s, session)
			if batch, err := s.ClaimQueuedBatch(ctx, reviewer, true, 1, testNow); err != nil || len(batch) != 1 {
				t.Fatalf("the reviewer took %d messages, %v", len(batch), err)
			}
			woken := 0
			s.OnMessagesUndelivered(func(domain.SessionID, time.Time) { woken++ })

			chat := conversation.ID
			if tc.reviewer {
				chat = reviewer
			}
			mustNoError(t, s.SettleUnboundRunningTurn(ctx, chat, session.ID, tc.turn, testNow))

			want := domain.ReportAcknowledged
			if tc.back {
				want = domain.ReportPending
			}
			for _, suffix := range []string{"first", "second"} {
				if got, _, err := s.GetReport(ctx, "report-"+suffix); err != nil || got.DeliveryState != want {
					t.Errorf("report of the %s message = %s, %v, want %s", suffix, got.DeliveryState, err, want)
				}
			}
			if (woken > 0) != tc.back {
				t.Errorf("%d wakes, want the reports to come by themselves: %v", woken, tc.back)
			}
		})
	}
}

// A worker can get another manager while its report is saved with a message. When
// the agent never gets that message, the report goes to the new manager.
func TestAReportGivenBackGoesToTheManagerItsWorkerHasNow(t *testing.T) {
	for name, fail := range map[string]func(context.Context, *sqlite.Store, domain.SessionID, string) error{
		"refused": func(ctx context.Context, s *sqlite.Store, _ domain.SessionID, _ string) error {
			return refused(ctx, s, "turn-first")
		},
		"not asked, the agent is gone": func(ctx context.Context, s *sqlite.Store, session domain.SessionID, conversation string) error {
			return s.SettleOrphanedTurns(ctx, session, conversation, testNow)
		},
		"not asked, the agent kept running": func(ctx context.Context, s *sqlite.Store, session domain.SessionID, conversation string) error {
			return s.SettleUnboundRunningTurn(ctx, conversation, session, "turn-first", testNow)
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s, session, conversation := seededChatConversation(t)
			worker, manager := managed(t, s, "branches", startedBy(session.ID)), managed(t, s, "branches", nil)
			fileReport(t, s, worker, session.ID, "r", func(rec *domain.ReportRecord) {
				rec.ProjectID, rec.AvailableAt = "branches", testNow
			})
			if batch, err := s.ClaimPendingReportBatch(ctx, domain.ReportLane{ProjectID: "branches", Target: session.ID}, "token", testNow); err != nil || len(batch) != 1 {
				t.Fatalf("claimed %+v, %v", batch, err)
			}
			change(t, s, worker, manager)
			appendBranchPrompt(t, s, session, conversation, "generation-root", "first", "first")
			_, err := s.AcknowledgeReportBatch(ctx, "branches", "token", testNow, "turn-first")
			mustNoError(t, err)
			_, err = s.ClaimQueuedBatch(ctx, conversation.ID, true, 0, testNow)
			mustNoError(t, err)

			mustNoError(t, fail(ctx, s, session.ID, conversation.ID))

			got, _, err := s.GetReport(ctx, "r")
			mustNoError(t, err)
			if got.TargetSessionID != manager || got.DeliveryState != domain.ReportPending || got.AvailableAt.Equal(domain.ReportHeldUntil) {
				t.Fatalf("report = %s for %s, due at %s, want it due for %s", got.DeliveryState, got.TargetSessionID, got.AvailableAt, manager)
			}
		})
	}
}

// Only a failed message of its own that no report belongs to gave them back. A
// retry and an edit repeat the reports in another message's text.
func TestWhichMessagesGaveTheirReportsBack(t *testing.T) {
	ctx := context.Background()
	s, session, conversation := seededChatConversation(t)
	gave := func(turnID string, want bool) {
		t.Helper()
		if got, err := s.TurnGaveReportsBack(ctx, turnID); err != nil || got != want {
			t.Errorf("%s gave its reports back = %v, %v, want %v", turnID, got, err, want)
		}
	}
	fail := func(turnID string) {
		t.Helper()
		mustNoError(t, s.SettleRefusedBatchLead(ctx, turnID, nil, "failed", testNow))
	}

	carriedReport(t, s, session, conversation, "first")
	gave("turn-first", false)
	fail("turn-first")
	gave("turn-first", false) // The agent may have it.
	mustNoError(t, refused(ctx, s, "turn-first"))
	gave("turn-first", true)

	created, err := s.AppendRetryUserMessage(ctx, conversation.ID, session.ID, "generation-root",
		domain.ConversationMessage{ID: "message-retry", Origin: domain.MessageOriginHuman, Text: "first"}, "turn-retry", "turn-first", testNow)
	if err != nil || !created {
		t.Fatalf("retry: %v, %v", created, err)
	}
	fail("turn-retry")
	gave("turn-retry", false)

	branch := domain.ConversationBranch{
		ID: "branch-edit", ConversationID: conversation.ID, SessionID: session.ID, ProviderConversationID: "thread-edit",
		ParentBranchID: conversation.ActiveBranchID, ReplacedTurnID: "turn-first",
	}
	mustNoError(t, s.CreateConversationBranch(ctx, branch, testNow))
	activateTestBranch(t, s, session, conversation, branch.ID, "thread-edit", "generation-edit")
	appendBranchPrompt(t, s, session, conversation, "generation-edit", "edit", "first, edited")
	mustNoError(t, s.UpdateConversationBranchReplacement(ctx, branch.ID, "turn-edit"))
	fail("turn-edit")
	gave("turn-edit", false)
	mustNoError(t, s.SettleTurnByID(ctx, "turn-edit", domain.TurnStateInterrupted, "", testNow))
	gave("turn-edit", false)

	gave("turn-of-nobody", false)
}

// Quitting the app closes messages as stopped, not as failed. Those it caught
// before the send was tried gave their reports back too.
func TestWhichMessagesAQuitClosedGaveTheirReportsBack(t *testing.T) {
	for name, tc := range map[string]struct {
		before func(context.Context, *sqlite.Store) error
		want   bool
	}{
		"the agent was not asked": {before: func(context.Context, *sqlite.Store) error { return nil }, want: true},
		"the send was tried": {before: func(ctx context.Context, s *sqlite.Store) error {
			return s.MarkTurnProviderDeliveryAttempted(ctx, "turn-first")
		}},
		"the agent's turn is known": {before: func(ctx context.Context, s *sqlite.Store) error {
			return s.BindTurnToProvider(ctx, "turn-first", "provider-first", testNow)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			s, session, conversation := seededChatConversation(t)
			for _, suffix := range []string{"first", "second"} {
				carriedReport(t, s, session, conversation, suffix)
			}
			created, err := s.AppendRetryUserMessage(ctx, conversation.ID, session.ID, "generation-root",
				domain.ConversationMessage{ID: "message-retry", Origin: domain.MessageOriginHuman, Text: "first"}, "turn-retry", "turn-first", testNow)
			if err != nil || !created {
				t.Fatalf("retry: %v, %v", created, err)
			}
			if batch, err := s.ClaimQueuedBatch(ctx, conversation.ID, true, 0, testNow); err != nil || len(batch) != 3 {
				t.Fatalf("took %d messages, %v", len(batch), err)
			}
			mustNoError(t, tc.before(ctx, s))
			_, err = s.CleanupOwnedControllerWorkForQuit(ctx, session.ID, conversation.ID, "generation-root", testNow)
			mustNoError(t, err)

			for turnID, want := range map[string]bool{"turn-first": tc.want, "turn-second": tc.want, "turn-retry": false} {
				turn, err := s.TurnByID(ctx, turnID)
				mustNoError(t, err)
				if turn.State != domain.TurnStateInterrupted {
					t.Errorf("%s is %s after the quit", turnID, turn.State)
				}
				if got, err := s.TurnGaveReportsBack(ctx, turnID); err != nil || got != want {
					t.Errorf("%s gave its reports back = %v, %v, want %v", turnID, got, err, want)
				}
			}
		})
	}
}
