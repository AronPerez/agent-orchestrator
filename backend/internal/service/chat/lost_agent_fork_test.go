package chat_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// lostConnection is what a persistent chat's controller sees when its
// connection to the host drops.
var lostConnection = ports.ChatEvent{
	Kind: ports.ChatEventControllerState, ControllerState: ports.ChatControllerStopped,
	Err: ports.ErrChatRecoveryInconclusive,
}

// loseAgent drops the connection of h's controller.
func loseAgent(t *testing.T, h *harness) {
	t.Helper()
	h.conv.emit(lostConnection)
	_ = h.conv.Close()
	h.ctrl.Wait()
}

// detachingConversation keeps its provider on close, and its connection drops
// as a daemon detaches from it.
type detachingConversation struct{ *fakeConversation }

func (c detachingConversation) PreservesProviderOnClose() bool { return true }

func (c detachingConversation) Close() error {
	c.emit(lostConnection)
	return c.fakeConversation.Close()
}

var quickLooks = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond, time.Millisecond}

// busyChat is a chat working on one turn, with another session's message
// waiting behind it.
type busyChat struct {
	*harness
	box     *noteBox
	waiting string
	looks   atomic.Int32
}

func newBusyChat(t *testing.T, conv ports.ChatConversation, fake *fakeConversation) *busyChat {
	t.Helper()
	st := openStore(t)
	next := newFakeConversation()
	next.turnSeq = 10
	b := &busyChat{box: &noteBox{}}
	svc := nextDaemon(t, st, b.box, conv, next)
	b.harness = runChat(t, svc, st, testSession, fake)
	b.svc = svc
	sender := otherSession(t, st, "Builder", domain.SessionModeTUI)
	b.waiting = queueBehindWork(t, b.harness, relayed(sender, "please check"))[0]
	return b
}

// hostGoneAfter answers the looks: the host is gone from look n on.
func (b *busyChat) hostGoneAfter(n int32) {
	b.svc.SetLostAgentCheck(func(domain.SessionID) bool { return b.looks.Add(1) >= n }, quickLooks...)
}

func (b *busyChat) settle() {
	b.svc.WaitForLostAgentChecks()
	b.svc.WaitForUndeliveredNotices()
}

// states returns the state of the running turn and of the waiting message, and
// what closed the message.
func (b *busyChat) states(t *testing.T) (running, waiting domain.TurnState, why string) {
	t.Helper()
	conversation, err := b.st.ConversationForSession(context.Background(), testSession)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := b.st.LoadConversationSnapshot(context.Background(), conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, turn := range snapshot.Turns {
		switch {
		case turn.ID == b.waiting:
			waiting, why = turn.State, turn.ErrorMessage
		case running == "":
			running = turn.State
		}
	}
	return running, waiting, why
}

func (b *busyChat) requireClosed(t *testing.T) {
	t.Helper()
	running, waiting, why := b.states(t)
	if running != domain.TurnStateFailed || waiting != domain.TurnStateFailed || why != domain.TurnErrorNeverDelivered {
		t.Fatalf("running = %s, waiting = %s (%q), want both failed and the message never delivered", running, waiting, why)
	}
	if got := b.box.sent(); len(got) != 1 {
		t.Fatalf("notes = %+v, want one", got)
	}
}

func (b *busyChat) requireUntouched(t *testing.T) {
	t.Helper()
	running, waiting, _ := b.states(t)
	if running != domain.TurnStateRunning || waiting != domain.TurnStateQueued {
		t.Fatalf("running = %s, waiting = %s, want both left as they were", running, waiting)
	}
	if got := b.box.sent(); len(got) != 0 {
		t.Fatalf("notes = %+v, want none", got)
	}
}

func TestACrashedAgentsWorkIsClosedWithoutAResume(t *testing.T) {
	conv := newFakeConversation()
	b := newBusyChat(t, conv, conv)
	// The host needs a moment to end, so the first looks still find it.
	b.hostGoneAfter(3)

	loseAgent(t, b.harness)
	b.settle()

	b.requireClosed(t)
	if got := b.looks.Load(); got != 3 {
		t.Fatalf("looks = %d, want it to stop at the first proof", got)
	}
	// A resume afterwards finds nothing left to tell about.
	startChat(t, b.svc, testSession)
	b.settle()
	b.requireClosed(t)
}

func TestALostConnectionWithoutProofKeepsTheWork(t *testing.T) {
	conv := newFakeConversation()
	b := newBusyChat(t, conv, conv)
	// A host that is alive, or was killed with its agent still unaccounted for.
	b.hostGoneAfter(100)

	loseAgent(t, b.harness)
	b.settle()

	b.requireUntouched(t)
	if got := b.looks.Load(); got != int32(len(quickLooks)) {
		t.Fatalf("looks = %d, want %d and no more", got, len(quickLooks))
	}
}

func TestADetachingServiceKeepsTheWork(t *testing.T) {
	detaches := map[string]func(*testing.T, *busyChat){
		"the service stops": func(_ *testing.T, b *busyChat) { b.svc.StopAll(context.Background()) },
		"one controller closes": func(t *testing.T, b *busyChat) {
			if err := b.ctrl.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, detach := range detaches {
		t.Run(name, func(t *testing.T) {
			conv := newFakeConversation()
			b := newBusyChat(t, detachingConversation{conv}, conv)
			b.hostGoneAfter(1)

			detach(t, b)
			b.settle()

			b.requireUntouched(t)
			if got := b.looks.Load(); got != 0 {
				t.Fatalf("looks = %d after a deliberate detach, want none", got)
			}
		})
	}
}

func TestAResumeThatWinsTheRaceIsLeftAlone(t *testing.T) {
	conv := newFakeConversation()
	b := newBusyChat(t, conv, conv)
	looking, proof := make(chan struct{}), make(chan struct{})
	b.svc.SetLostAgentCheck(func(domain.SessionID) bool {
		close(looking)
		<-proof
		return true
	}, time.Millisecond)
	loseAgent(t, b.harness)
	select {
	case <-looking:
	case <-time.After(5 * time.Second):
		t.Fatal("nobody looked for the lost agent")
	}

	// The next agent starts, and works, while the old one is being looked for.
	ctrl := startChat(t, b.svc, testSession)
	turn, err := ctrl.Send(context.Background(), ports.ChatUserMessage{
		Text: "carry on", ClientMessageID: "resumed", Origin: domain.MessageOriginHuman,
	})
	if err != nil {
		t.Fatal(err)
	}
	close(proof)
	b.settle()

	snapshot := b.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		_, ok := turnByID(s, turn.ID)
		return ok
	})
	resumed, _ := turnByID(snapshot, turn.ID)
	if resumed.State == domain.TurnStateFailed {
		t.Fatalf("the new agent's turn = %s (%q), want it left alone", resumed.State, resumed.ErrorMessage)
	}
	if got := b.box.sent(); len(got) != 1 {
		t.Fatalf("notes = %+v, want only the one the resume sent", got)
	}
}

func TestAUsageLimitKeepsItsQueueWhenTheAgentCrashes(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.svc.SetLostAgentCheck(func(domain.SessionID) bool { return true }, quickLooks...)
	turn, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{
		Text: "finish this task", ClientMessageID: "c-limited", Origin: domain.MessageOriginHuman,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: turn.ProviderTurnID,
		TurnState: domain.TurnStateFailed, Err: errors.New(timedUsageLimit)})
	failedTurnSnapshot(t, h, turn.ID)
	if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{
		Text: "agent note", ClientMessageID: "c-agent", Origin: domain.MessageOriginAutomation,
	}); err != nil {
		t.Fatal(err)
	}

	loseAgent(t, h)
	h.svc.WaitForLostAgentChecks()

	assertTurnStaysQueued(t, h, "agent note")
}

func TestReportsWaitingAtACrashedAgentAreDeliveredOnce(t *testing.T) {
	conv := newFakeConversation()
	b := newBusyChat(t, conv, conv)
	ctx := context.Background()
	if _, err := b.st.CreateSession(ctx, domain.SessionRecord{
		ProjectID: testProject, Kind: domain.KindOrchestrator, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
		Activity: domain.Activity{State: domain.ActivityIdle},
	}); err != nil {
		t.Fatal(err)
	}
	worker := otherSession(t, b.st, "Reporter", domain.SessionModeChat)
	now := time.Now().UTC()
	for _, note := range []string{"tests pass", "ready to merge"} {
		if _, err := b.st.CreateReport(ctx, domain.ReportRecord{
			ID: note, SessionID: worker, ProjectID: testProject, State: domain.ReportCheckpoint, Note: note,
			CreatedAt: now, AvailableAt: now, DeliveryState: domain.ReportPending, RepeatCount: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	if claimed, err := b.st.ClaimPendingReportBatch(ctx, domain.ReportLane{ProjectID: testProject}, "claim", now); err != nil || len(claimed) != 2 {
		t.Fatalf("claimed = %+v, %v", claimed, err)
	}
	if _, err := b.st.AcknowledgeReportBatch(ctx, testProject, "claim", now, b.waiting); err != nil {
		t.Fatal(err)
	}
	quiet := &idleStore{Store: b.st, idle: make(chan struct{})}
	delivered := make(submitted, 4)
	coordinator := reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: quiet, Delivery: delivered})
	b.svc.SetReportCoordinator(coordinator)
	running, cancel := context.WithCancel(ctx)
	done := coordinator.Start(running)
	t.Cleanup(func() {
		cancel()
		<-done
	})
	select {
	case <-quiet.idle:
	case <-time.After(5 * time.Second):
		t.Fatal("the coordinator never went idle")
	}
	b.hostGoneAfter(1)

	loseAgent(t, b.harness)
	b.settle()

	select {
	case message := <-delivered:
		if !strings.Contains(message, "tests pass") || !strings.Contains(message, "ready to merge") {
			t.Fatalf("delivered = %q, want both reports", message)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the reports put back by the close were not delivered")
	}
	select {
	case message := <-delivered:
		t.Fatalf("delivered again: %q", message)
	case <-time.After(200 * time.Millisecond):
	}
}

// After a restart there is no controller: the start check settles the chat.
func TestSettlingALostAgentAfterARestart(t *testing.T) {
	now := time.Now().UTC()
	for name, tc := range map[string]struct {
		keep func(t *testing.T, b *busyChat)
	}{
		"its work is closed": {},
		"a sleeping session keeps its queue": {keep: func(t *testing.T, b *busyChat) {
			record, _, err := b.st.GetSession(context.Background(), testSession)
			if err != nil {
				t.Fatal(err)
			}
			if changed, err := b.st.SetSessionHibernated(context.Background(), testSession, record.Revision, &now); err != nil || !changed {
				t.Fatalf("hibernate = %v, %v", changed, err)
			}
		}},
		"a failed version switch keeps its queue": {keep: func(t *testing.T, b *busyChat) {
			if err := b.st.SetSessionVersionSwitchFailed(context.Background(), testSession, "2.0", now); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			conv := newFakeConversation()
			b := newBusyChat(t, detachingConversation{conv}, conv)
			b.svc.StopAll(context.Background())
			restarted := nextDaemon(t, b.st, b.box)
			if tc.keep != nil {
				tc.keep(t, b)
			}

			if err := restarted.SettleLostAgent(context.Background(), testSession); err != nil {
				t.Fatal(err)
			}
			restarted.WaitForUndeliveredNotices()

			if tc.keep != nil {
				b.requireUntouched(t)
				return
			}
			b.requireClosed(t)
			// Running it again, as a later archive does, sends no second note.
			if err := restarted.SettleLostAgent(context.Background(), testSession); err != nil {
				t.Fatal(err)
			}
			restarted.WaitForUndeliveredNotices()
			b.requireClosed(t)
		})
	}
}
