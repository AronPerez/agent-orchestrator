package chat_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// queuedReports is an orchestrator at work, with a worker whose reports ride on
// the messages queued behind that turn.
type queuedReports struct {
	*harness
	t       *testing.T
	worker  domain.SessionID
	quiet   *idleStore
	wakes   submitted
	reports *reportsvc.Coordinator
}

func newQueuedReports(t *testing.T) *queuedReports {
	t.Helper()
	return queueReportsOn(t, newHarness(t))
}

func queueReportsOn(t *testing.T, h *harness) *queuedReports {
	t.Helper()
	q := &queuedReports{
		harness: h, t: t,
		worker: otherSession(t, h.st, "Reporter", domain.SessionModeChat),
		quiet:  &idleStore{Store: h.st, idle: make(chan struct{})},
		wakes:  make(submitted, 4),
	}
	q.reports = reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: q.quiet, Delivery: q.wakes})
	h.svc.SetReportCoordinator(q.reports)
	q.send("running")
	h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-1"})
	return q
}

func (q *queuedReports) report(note string) {
	q.t.Helper()
	now := time.Now().UTC()
	if _, err := q.st.CreateReport(context.Background(), domain.ReportRecord{
		ID: note, SessionID: q.worker, ProjectID: testProject, State: domain.ReportCheckpoint, Note: note,
		CreatedAt: now, AvailableAt: now, DeliveryState: domain.ReportPending, RepeatCount: 1,
	}); err != nil {
		q.t.Fatal(err)
	}
}

func (q *queuedReports) send(text string) string {
	q.t.Helper()
	turn, err := q.svc.Send(context.Background(), testSession, ports.ChatUserMessage{Text: text, Origin: domain.MessageOriginHuman})
	if err != nil {
		q.t.Fatalf("send %q: %v", text, err)
	}
	return turn.ID
}

func (q *queuedReports) delete(turnID string) {
	q.t.Helper()
	if err := q.svc.CancelQueuedTurn(context.Background(), testSession, turnID); err != nil {
		q.t.Fatalf("delete: %v", err)
	}
}

// owes checks who has the report: the turn that delivered it, or "" for nobody yet.
func (q *queuedReports) owes(note, turnID string) {
	q.t.Helper()
	got, found, err := q.st.GetReport(context.Background(), note)
	want := domain.ReportAcknowledged
	if turnID == "" {
		want = domain.ReportPending
	}
	if err != nil || !found || got.DeliveryState != want || got.DeliveredTurnID != turnID {
		q.t.Fatalf("report %q = %s in turn %q, want %s in %q (err %v)", note, got.DeliveryState, got.DeliveredTurnID, want, turnID, err)
	}
}

// startCoordinator runs the wakes and returns once there is nothing left to do.
func (q *queuedReports) startCoordinator() {
	q.t.Helper()
	running, cancel := context.WithCancel(context.Background())
	done := q.reports.Start(running)
	q.t.Cleanup(func() {
		cancel()
		<-done
	})
	select {
	case <-q.quiet.idle:
	case <-time.After(5 * time.Second):
		q.t.Fatal("the coordinator never went idle")
	}
}

// noWake checks that nothing is sent: a wake would release a held queue.
func (q *queuedReports) noWake() {
	q.t.Helper()
	select {
	case message := <-q.wakes:
		q.t.Fatalf("woke with %q", message)
	case <-time.After(300 * time.Millisecond):
	}
}

// failRunningTurn leaves whatever is queued held for the person.
func (q *queuedReports) failRunningTurn() {
	q.t.Helper()
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted,
		ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateFailed})
	q.awaitSnapshot(q.t, func(s store.ConversationSnapshot) bool { return s.Turns[0].State == domain.TurnStateFailed })
}

func (q *queuedReports) queued(turnID string) domain.ConversationMessage {
	q.t.Helper()
	conversation, err := q.st.ConversationForSession(context.Background(), testSession)
	if err != nil {
		q.t.Fatal(err)
	}
	message, err := q.st.QueuedTurnMessage(context.Background(), conversation.ID, turnID)
	if err != nil {
		q.t.Fatalf("read queued message %s: %v", turnID, err)
	}
	return message
}

// carries checks a queued message: what was typed, and each note once in one hidden block.
func (q *queuedReports) carries(turnID, typed string, notes ...string) {
	q.t.Helper()
	text := q.queued(turnID).Text
	ok := domain.TypedText(text) == typed && strings.Count(text, "<ao-worker-reports>") == 1
	for _, note := range notes {
		q.owes(note, turnID)
		ok = ok && strings.Count(text, note) == 1
	}
	if !ok {
		q.t.Fatalf("queued message = %q", text)
	}
}

func (q *queuedReports) finishRunningTurn() string {
	q.t.Helper()
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted,
		ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateCompleted})
	q.awaitSnapshot(q.t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	return q.conv.sentMessages()[1].Text
}

func TestDeletingAQueuedMessageThenSendingDeliversItsReportOnce(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	first := q.send("first try")
	q.owes("tests pass", first)

	q.delete(first)
	q.owes("tests pass", "")

	second := q.send("second try")
	q.owes("tests pass", second)
	got := q.finishRunningTurn()
	if strings.Count(got, "tests pass") != 1 || !strings.HasPrefix(got, "second try\n\n<ao-worker-reports>") {
		t.Fatalf("the agent is sent %q", got)
	}
}

// With nothing else queued, the next wake carries it.
func TestDeletingTheOnlyQueuedMessageWakesForItsReport(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	only := q.send("only one")

	q.startCoordinator()

	q.delete(only)
	select {
	case message := <-q.wakes:
		if strings.Count(message, "tests pass") != 1 {
			t.Fatalf("wake = %q", message)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no wake carried the deleted message's report")
	}
}

// Another message is waiting, so it takes the report: nothing is sent that would
// not have been, and a queue held after a failed turn stays held.
func TestDeletingAHeldMessageMovesItsReportToTheNextOne(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	first := q.send("first")
	second := q.send("second")
	q.failRunningTurn()
	q.startCoordinator()
	before := q.queued(second)

	q.delete(first)
	q.carries(second, "second", "tests pass")
	// An editor opened before the move must not save over it.
	if got := q.queued(second).Revision; got == before.Revision {
		t.Fatalf("revision stayed %d", got)
	}
	q.noWake()
	if got := len(q.conv.sentMessages()); got != 1 {
		t.Fatalf("the agent got %d messages, want the held one kept back", got)
	}

	// The person carries on.
	q.send("third")
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return len(q.conv.sentMessages()) == 2 })
	if got := sentTo("tests pass", q.conv); got != 1 {
		t.Fatalf("the agent got the report %d times", got)
	}
}

// chatDelivery sends a report wake into the chat, as the daemon does.
type chatDelivery struct {
	submitted // for Interrupt
	svc       *chatsvc.Service
}

func (d chatDelivery) Submit(ctx context.Context, id domain.SessionID, message, key string) (string, error) {
	return d.svc.RelayChatTurnWithID(ctx, id, message, key)
}

// A wake is all report, so deleting a queued one hands on its whole text.
func TestDeletingAQueuedWakeMovesItsReportToTheNextMessage(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	wake := reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: q.st, Delivery: chatDelivery{svc: q.svc}})
	if _, err := wake.RunDue(context.Background()); err != nil {
		t.Fatal(err)
	}
	conversation, err := q.st.ConversationForSession(context.Background(), testSession)
	if err != nil {
		t.Fatal(err)
	}
	queued, err := q.st.NextQueuedTurn(context.Background(), conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	q.owes("tests pass", queued.TurnID)
	second := q.send("second")
	q.failRunningTurn()
	q.startCoordinator()

	q.delete(queued.TurnID)
	q.carries(second, "second", "tests pass")
	if got := len(q.conv.sentMessages()); got != 1 {
		t.Fatalf("the agent got %d messages, want the held one kept back", got)
	}
}

func TestDeletingHeldMessagesInTurnKeepsOneBlockUntilNoneIsQueued(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	first := q.send("first")
	q.report("ready to merge")
	second := q.send("second")
	third := q.send("third")
	q.failRunningTurn()

	// The one that goes next already carries its own.
	q.delete(second)
	q.carries(first, "first", "tests pass", "ready to merge")

	q.delete(first)
	q.carries(third, "third", "tests pass", "ready to merge")

	q.delete(third)
	q.owes("tests pass", "")
	q.owes("ready to merge", "")
}

// A mention note is about the message it was written for, so it does not move
// with the reports.
func TestDeletingAQueuedMentionLeavesItsNoteBehind(t *testing.T) {
	q := newQueuedReports(t)
	alpha, beta := domain.MentionNote([]string{"Alpha"}, nil, nil), domain.MentionNote([]string{"Beta"}, nil, nil)
	mention := func(text, note string) string {
		turn, err := q.svc.Send(context.Background(), testSession,
			ports.ChatUserMessage{Text: text, Origin: domain.MessageOriginHuman, AgentNote: note})
		if err != nil {
			t.Fatal(err)
		}
		return turn.ID
	}
	q.report("tests pass")
	first := mention("ask Alpha", alpha)
	second := mention("ask Beta", beta)
	third := q.send("third")

	q.delete(first)
	q.carries(second, "ask Beta", "tests pass")
	if text := q.queued(second).Text; strings.Contains(text, alpha) || !strings.Contains(text, beta) {
		t.Fatalf("queued message = %q", text)
	}

	// Its own note now sits above the report in the block, and stays behind too.
	q.delete(second)
	q.carries(third, "third", "tests pass")
	if text := q.queued(third).Text; strings.Contains(text, alpha) || strings.Contains(text, beta) {
		t.Fatalf("queued message = %q", text)
	}
}

// Only a message the person wrote hides the block, so an automated one never takes it.
func TestDeletingWithOnlyAnAutomatedMessageLeftReturnsTheReport(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	first := q.send("first")
	relayed, err := q.svc.RelayChatTurn(context.Background(), testSession, "CI failed")
	if err != nil {
		t.Fatal(err)
	}
	q.startCoordinator()

	q.delete(first)
	q.owes("tests pass", "")
	q.noWake()
	q.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		for _, message := range s.Messages {
			if message.TurnID == relayed && message.Text != "CI failed" {
				t.Fatalf("automated message = %q", message.Text)
			}
		}
		return true
	})
}

// A delete that loses to dispatch is refused: the agent has the report.
func TestDeletingAMessageThatAlreadyStartedKeepsItsReportDelivered(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	first := q.send("first")
	q.finishRunningTurn()

	err := q.svc.CancelQueuedTurn(context.Background(), testSession, first)
	if !errors.Is(err, store.ErrQueuedTurnNotAvailable) {
		t.Fatalf("delete = %v, want the message gone from the queue", err)
	}
	q.owes("tests pass", first)
}

// sentTo counts how often note reached an agent.
func sentTo(note string, conversations ...*fakeConversation) int {
	n := 0
	for _, conv := range conversations {
		for _, message := range conv.sentMessages() {
			n += strings.Count(message.Text, note)
		}
	}
	return n
}

// Switching between chat and terminal drops the queue without sending it.
func TestAnInterfaceHandoffReturnsAQueuedMessagesReport(t *testing.T) {
	q := newQueuedReports(t)
	q.report("tests pass")
	q.send("queued")

	if err := q.svc.PrepareChatHandoff(context.Background(), testSession, domain.SessionInterfaceTransitionInterrupt); err != nil {
		t.Fatalf("handoff: %v", err)
	}
	q.owes("tests pass", "")

	q.svc.AbortChatHandoff(testSession)
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted,
		ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateInterrupted})
	q.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return s.Turns[0].State.Terminal() })
	next := q.send("next")
	q.owes("tests pass", next)
	if got := sentTo("tests pass", q.conv); got != 1 {
		t.Fatalf("the agent got the report %d times", got)
	}
}

// So does switching agents now, while one is working.
func TestAForcedAgentSwitchReturnsAQueuedMessagesReport(t *testing.T) {
	h, _, driver := newEditHarness(t, false)
	q := queueReportsOn(t, h)
	q.report("tests pass")
	q.send("queued")

	result, err := q.svc.SwitchProviderReport(context.Background(), testSession, domain.ProviderSwitchRequest{
		TargetHarness: domain.HarnessClaudeCode, IdempotencyKey: "forced", Force: true,
	})
	if err != nil || result.CancelledQueued != 1 {
		t.Fatalf("switch = %+v, %v", result, err)
	}
	q.owes("tests pass", "")

	next := q.send("next")
	q.owes("tests pass", next)
	if got := sentTo("tests pass", q.conv, driver.fresh); got != 1 {
		t.Fatalf("the agents got the report %d times", got)
	}
}
