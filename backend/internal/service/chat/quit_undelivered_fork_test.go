package chat_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// lingeringConversation keeps its stream open until the test ends it, like an
// agent that takes longer to stop than the quit waits.
type lingeringConversation struct{ *fakeConversation }

func (lingeringConversation) Terminate() error { return nil }

func (c lingeringConversation) end() { c.closeOnce.Do(func() { close(c.events) }) }

// Quitting the app closes whatever chat the first quit step could not stop.
func TestQuitEndsWaitingMessagesLikeAnyOtherStop(t *testing.T) {
	for name, stopFirst := range map[string]bool{
		// Another operation or an interface switch held the session.
		"the chat was not stopped first":                false,
		"the agent ends after the stop ran out of time": true,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			st := openStore(t)
			box := &noteBox{}
			receiverAgent := lingeringConversation{newFakeConversation()}
			// The sender is still running too: a note must not start its next turn.
			senderAgent := lingeringConversation{newFakeConversation()}
			senderAgent.turnSeq = 10
			svc := nextDaemon(t, st, box, receiverAgent, senderAgent)
			// Run before the service's own cleanup, which waits for both streams.
			t.Cleanup(receiverAgent.end)
			t.Cleanup(senderAgent.end)
			receiver := &harness{st: st, ctrl: startChat(t, svc, testSession), conv: receiverAgent.fakeConversation}
			sender := otherSession(t, st, "Builder", domain.SessionModeChat)
			busy := startChat(t, svc, sender)
			if _, err := st.CreateSession(ctx, domain.SessionRecord{
				ProjectID: testProject, Kind: domain.KindOrchestrator, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
			}); err != nil {
				t.Fatal(err)
			}
			waiting := queueBehindWork(t, receiver, relayed(sender, "please check"),
				ports.ChatUserMessage{Text: "a report", Origin: domain.MessageOriginDaemon})
			now := time.Now().UTC()
			if _, err := st.CreateReport(ctx, domain.ReportRecord{
				ID: "report-1", SessionID: sender, ProjectID: testProject, State: domain.ReportCheckpoint, Note: "tests pass",
				CreatedAt: now, AvailableAt: now, DeliveryState: domain.ReportPending, RepeatCount: 1,
			}); err != nil {
				t.Fatal(err)
			}
			if claimed, err := st.ClaimPendingReportBatch(ctx, domain.ReportLane{ProjectID: testProject}, "claim", now); err != nil || len(claimed) != 1 {
				t.Fatalf("claimed = %+v, %v", claimed, err)
			}
			if _, err := st.AcknowledgeReportBatch(ctx, testProject, "claim", now, waiting[1]); err != nil {
				t.Fatal(err)
			}

			quitting, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
			defer cancel()
			if stopFirst {
				if err := svc.Stop(quitting, testSession); err == nil {
					t.Fatal("Stop returned before the agent ended")
				}
			}
			if err := svc.TerminateAll(quitting); err == nil {
				t.Fatal("TerminateAll returned before the agent ended")
			}
			receiverAgent.end()
			receiver.ctrl.Wait()
			svc.WaitForUndeliveredNotices()

			for _, id := range waiting {
				turn, err := st.TurnByID(ctx, id)
				if err != nil || turn.State != domain.TurnStateFailed || turn.ErrorMessage != domain.TurnErrorNeverDelivered {
					t.Errorf("waiting turn %s = (%q, %q), %v; want never delivered", id, turn.State, turn.ErrorMessage, err)
				}
			}
			if pending, err := st.ListPendingReportSchedule(ctx, 10); err != nil || len(pending) != 1 {
				t.Errorf("pending reports = %+v, %v; want the waiting one back", pending, err)
			}
			if got := notesIn(t, st, sender); len(got) != 0 || len(box.sent()) != 0 || senderAgent.sendCallCount() != 0 {
				t.Fatalf("notes during the quit = %+v, terminal sends = %+v, sender turns = %d; want none",
					got, box.sent(), senderAgent.sendCallCount())
			}

			senderAgent.end()
			busy.Wait()

			want := []string{domain.UndeliveredNoticePrefix + waiting[0]}
			for _, next := range []string{"next launch", "second quit"} {
				agent := newFakeConversation()
				agent.turnSeq = 20
				daemon := nextDaemon(t, st, box, agent)
				startChat(t, daemon, sender)
				notes := notesIn(t, st, sender)
				if got := noteIDs(notes); !slices.Equal(got, want) {
					t.Fatalf("notes after the %s = %v, want %v", next, got, want)
				}
				if !strings.Contains(notes[0].Text, "was not delivered: the agent stopped first.") {
					t.Fatalf("note = %q", notes[0].Text)
				}
				if err := daemon.TerminateAll(ctx); err != nil {
					t.Fatalf("TerminateAll: %v", err)
				}
				daemon.WaitForUndeliveredNotices()
			}
		})
	}
}

// An idle provider switch carries its held queue to the next agent, even when
// the app quits meanwhile.
func TestQuitKeepsTheQueueAProviderSwitchCarriesOver(t *testing.T) {
	h, _, _ := newEditHarness(t, false)
	ctx := context.Background()
	holdQueueBehindUsageLimit(t, h)
	if err := h.ctrl.BeginIdleProviderSwitchHandoff(ctx, ""); err != nil {
		t.Fatalf("BeginIdleProviderSwitchHandoff: %v", err)
	}

	if err := h.svc.TerminateAll(ctx); err != nil {
		t.Fatalf("TerminateAll: %v", err)
	}
	h.ctrl.Wait()

	if queued := queuedTurns(t, h); queued != 1 {
		t.Fatalf("queued turns after the quit = %d, want the held message kept", queued)
	}
}
