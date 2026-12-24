package chat_test

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

type sentNote struct {
	to       domain.SessionID
	text, id string
}

type noteBox struct {
	mu    sync.Mutex
	notes []sentNote
	// relay, when set, answers each send.
	relay     func(context.Context, sentNote) error
	archiving []domain.SessionID
}

func (b *noteBox) notices() chatsvc.UndeliveredNotices {
	return chatsvc.UndeliveredNotices{
		SendTerminal: func(ctx context.Context, to domain.SessionID, text, id string) error {
			note := sentNote{to: to, text: text, id: id}
			b.mu.Lock()
			b.notes = append(b.notes, note)
			relay := b.relay
			b.mu.Unlock()
			if relay == nil {
				return nil
			}
			return relay(ctx, note)
		},
		Archiving: func(id domain.SessionID) bool { return slices.Contains(b.archiving, id) },
	}
}

func (b *noteBox) sent() []sentNote {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.notes)
}

// otherSession adds a second worker to the store, in a chat or a terminal.
func otherSession(t *testing.T, st *store.Store, name string, mode domain.SessionMode) domain.SessionID {
	t.Helper()
	record, err := st.CreateSession(context.Background(), domain.SessionRecord{
		ProjectID: testProject, Kind: domain.KindWorker, Harness: domain.HarnessCodex,
		Mode: mode, DisplayName: name,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record.ID
}

// runChat starts id's chat on svc, whose next agent is agent.
func runChat(t *testing.T, svc *chatsvc.Service, st *store.Store, id domain.SessionID, agent *fakeConversation) *harness {
	t.Helper()
	return &harness{st: st, ctrl: startChat(t, svc, id), conv: agent}
}

// notesIn returns the notes in id's chat.
func notesIn(t *testing.T, st *store.Store, id domain.SessionID) []domain.ConversationMessage {
	t.Helper()
	conversation, err := st.ConversationForSession(context.Background(), id)
	if errors.Is(err, store.ErrConversationNotFound) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	messages, err := st.ConversationMessages(context.Background(), conversation.ID)
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(messages, func(m domain.ConversationMessage) bool {
		return !strings.HasPrefix(m.ClientMessageID, domain.UndeliveredNoticePrefix)
	})
}

func noteIDs(notes []domain.ConversationMessage) []string {
	ids := make([]string, len(notes))
	for i, note := range notes {
		ids[i] = note.ClientMessageID
	}
	return ids
}

// queueBehindWork leaves ctrl working on one turn with messages waiting behind
// it, and returns the waiting turn ids.
func queueBehindWork(t *testing.T, h *harness, messages ...ports.ChatUserMessage) []string {
	t.Helper()
	ctx := context.Background()
	running, err := h.ctrl.Send(ctx, ports.ChatUserMessage{Text: "work", ClientMessageID: "work", Origin: domain.MessageOriginHuman})
	if err != nil {
		t.Fatal(err)
	}
	h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: running.ProviderTurnID})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		turn, ok := turnByID(s, running.ID)
		return ok && turn.State == domain.TurnStateRunning
	})
	var waiting []string
	for i, msg := range messages {
		if msg.ClientMessageID == "" {
			msg.ClientMessageID = fmt.Sprintf("waiting-%d", i)
		}
		turn, err := h.ctrl.Send(ctx, msg)
		if err != nil {
			t.Fatal(err)
		}
		if turn.State != domain.TurnStateQueued {
			t.Fatalf("message %d = %s, want queued", i, turn.State)
		}
		waiting = append(waiting, turn.ID)
	}
	return waiting
}

func relayed(sender domain.SessionID, text string) ports.ChatUserMessage {
	return ports.ChatUserMessage{
		Text: "[from " + string(sender) + "] " + text, Origin: domain.MessageOriginAutomation,
		SenderSessionID: string(sender),
	}
}

// daemons keeps each one's ids apart in a shared store.
var daemons atomic.Int32

// nextDaemon serves the same store with fresh agents, one per start.
func nextDaemon(t *testing.T, st *store.Store, box *noteBox, agents ...ports.ChatConversation) *chatsvc.Service {
	t.Helper()
	daemon := daemons.Add(1)
	var ids atomic.Int32
	svc := chatsvc.New(chatsvc.Options{
		Store: st, Reader: fullSnapshotReader(st), Sessions: st,
		Drivers: fakeRegistry{driver: &sequenceDriver{conversations: agents}},
		Log:     slog.New(slog.DiscardHandler),
		NewID:   func() string { return fmt.Sprintf("daemon%d-%d", daemon, ids.Add(1)) },
	})
	svc.SetUndeliveredNotices(box.notices())
	t.Cleanup(func() {
		svc.WaitForUndeliveredNotices()
		svc.StopAll(context.Background())
	})
	return svc
}

func startChat(t *testing.T, svc *chatsvc.Service, id domain.SessionID) *chatsvc.Controller {
	t.Helper()
	ctrl, err := svc.Start(context.Background(), chatsvc.StartConfig{
		SessionID: id, ProjectID: testProject, Harness: domain.HarnessCodex, WorkspacePath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Start %s: %v", id, err)
	}
	svc.WaitForUndeliveredNotices()
	return ctrl
}

func stopChat(t *testing.T, svc *chatsvc.Service, id domain.SessionID) {
	t.Helper()
	if err := svc.Stop(context.Background(), id); err != nil {
		t.Fatalf("Stop %s: %v", id, err)
	}
	svc.WaitForUndeliveredNotices()
}

func nameReceiver(t *testing.T, st *store.Store, name string, terminated bool) {
	t.Helper()
	record, _, err := st.GetSession(context.Background(), testSession)
	if err != nil {
		t.Fatal(err)
	}
	record.IsTerminated = terminated
	if err := st.UpdateSession(context.Background(), record); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RenameSession(context.Background(), testSession, name, record.UpdatedAt); err != nil {
		t.Fatal(err)
	}
}

func TestSenderIsToldOnceAboutEachMessageThatNeverArrived(t *testing.T) {
	h := newHarness(t)
	box := &noteBox{}
	h.svc.SetUndeliveredNotices(box.notices())
	sender := otherSession(t, h.st, "Builder", domain.SessionModeTUI)
	nameReceiver(t, h.st, "Planner", false)
	waiting := queueBehindWork(t, h, relayed(sender, "please check"), relayed(sender, "and this"))

	stopChat(t, h.svc, testSession)

	want := func(text string) string {
		return "Your message to [Planner](ao://sessions/p1/p1-1) was not delivered: the agent stopped first. " +
			"Send it again if it is still needed.\n\nYour message:\n" + text
	}
	expected := []sentNote{
		{to: sender, text: want("please check"), id: domain.UndeliveredNoticePrefix + waiting[0]},
		{to: sender, text: want("and this"), id: domain.UndeliveredNoticePrefix + waiting[1]},
	}
	if got := box.sent(); !slices.Equal(got, expected) {
		t.Fatalf("notes = %+v, want %+v", got, expected)
	}
	// The next start closes what a dead controller left; these are closed already.
	startChat(t, nextDaemon(t, h.st, box, newFakeConversation()), testSession)
	if got := box.sent(); len(got) != 2 {
		t.Fatalf("notes after the next start = %+v, want the same two", got)
	}
}

func TestSenderIsToldWhenTheNextStartClosesItsMessage(t *testing.T) {
	st := openStore(t)
	box := &noteBox{}
	// A kept provider: the daemon detaches and leaves the queue in place.
	kept := &terminatingConversation{fakeConversation: newFakeConversation()}
	first := nextDaemon(t, st, box, kept)
	ctrl := startChat(t, first, testSession)
	sender := otherSession(t, st, "Builder", domain.SessionModeTUI)
	queueBehindWork(t, &harness{st: st, ctrl: ctrl, conv: kept.fakeConversation}, relayed(sender, "please check"))
	first.StopAll(context.Background())
	first.WaitForUndeliveredNotices()
	if got := box.sent(); len(got) != 0 {
		t.Fatalf("notes during shutdown = %+v", got)
	}

	fresh := newFakeConversation()
	fresh.turnSeq = 10
	startChat(t, nextDaemon(t, st, box, fresh), testSession)

	if got := box.sent(); len(got) != 1 || got[0].to != sender {
		t.Fatalf("notes = %+v, want one to %s", got, sender)
	}
}

// A daemon shutting down cannot deliver; the sender hears when its chat starts.
func TestSenderIsToldAtItsNextStartWhatShutdownClosed(t *testing.T) {
	h := newHarness(t)
	box := &noteBox{}
	h.svc.SetUndeliveredNotices(box.notices())
	sender := otherSession(t, h.st, "Builder", domain.SessionModeChat)
	waiting := queueBehindWork(t, h, relayed(sender, "please check"))
	h.svc.StopAll(context.Background())
	h.svc.WaitForUndeliveredNotices()
	if got := notesIn(t, h.st, sender); len(got) != 0 {
		t.Fatalf("notes during shutdown = %+v", got)
	}

	startChat(t, nextDaemon(t, h.st, box, newFakeConversation()), sender)

	want := []string{domain.UndeliveredNoticePrefix + waiting[0]}
	if got := noteIDs(notesIn(t, h.st, sender)); !slices.Equal(got, want) {
		t.Fatalf("notes = %v, want %v", got, want)
	}
}

// Ending a Chat orchestrator closes its waiting messages with no controller.
func TestSenderIsToldWhenItsMessageIsClosedWithoutAController(t *testing.T) {
	h := newHarness(t)
	box := &noteBox{}
	h.svc.SetUndeliveredNotices(box.notices())
	sender := otherSession(t, h.st, "Builder", domain.SessionModeTUI)
	queueBehindWork(t, h, relayed(sender, "please check"))
	ctx := context.Background()
	conversation, err := h.st.ConversationForSession(ctx, testSession)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.CloseRetiredController(ctx, testSession, time.Now()); err != nil {
		t.Fatal(err)
	}

	if _, err := h.st.CleanupOwnedControllerWork(ctx, testSession, conversation.ID, "", false, time.Now()); err != nil {
		t.Fatal(err)
	}
	h.svc.WaitForUndeliveredNotices()

	if got := box.sent(); len(got) != 1 || got[0].to != sender {
		t.Fatalf("notes = %+v, want one to %s", got, sender)
	}
}

// A note is never a reason to start an agent.
func TestNoteNeverStartsItsSender(t *testing.T) {
	for name, asleep := range map[string]bool{"stopped": false, "asleep": true} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			box := &noteBox{}
			h.svc.SetUndeliveredNotices(box.notices())
			var wakes atomic.Int32
			h.svc.SetWakeCallback(func(context.Context, domain.SessionID) error {
				wakes.Add(1)
				return nil
			})
			sender := otherSession(t, h.st, "Builder", domain.SessionModeChat)
			sleep := func(at *time.Time) {
				record, _, err := h.st.GetSession(context.Background(), sender)
				if err != nil {
					t.Fatal(err)
				}
				if applied, err := h.st.SetSessionHibernated(context.Background(), sender, record.Revision, at); err != nil || !applied {
					t.Fatalf("set hibernated = %v, %v", applied, err)
				}
			}
			if asleep {
				now := time.Now()
				sleep(&now)
			}
			waiting := queueBehindWork(t, h, relayed(sender, "please check"))

			stopChat(t, h.svc, testSession)

			if got := notesIn(t, h.st, sender); len(got) != 0 || len(box.sent()) != 0 || wakes.Load() != 0 {
				t.Fatalf("notes = %+v, terminal sends = %+v, wakes = %d; want the sender left alone", got, box.sent(), wakes.Load())
			}
			if asleep {
				// A resume clears the sleep marker before it starts the chat.
				sleep(nil)
			}
			startChat(t, nextDaemon(t, h.st, box, newFakeConversation()), sender)
			want := []string{domain.UndeliveredNoticePrefix + waiting[0]}
			if got := noteIDs(notesIn(t, h.st, sender)); !slices.Equal(got, want) {
				t.Fatalf("notes = %v, want %v", got, want)
			}
		})
	}
}

// A note must not write into a conversation another program has or wrote to.
func TestNoteIsHeldFromAChatAnotherProgramUses(t *testing.T) {
	for name, wrote := range map[string]bool{"open elsewhere": false, "written elsewhere": true} {
		t.Run(name, func(t *testing.T) {
			// testSession is the sender here: its provider can be stopped and resumed.
			h, conv, _ := resumingHarness(t, false)
			ctx := context.Background()
			box := &noteBox{}
			h.svc.SetUndeliveredNotices(box.notices())
			receiver := otherSession(t, h.st, "Planner", domain.SessionModeChat)
			record, _, err := h.st.GetSession(ctx, receiver)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := h.st.CreateConversation(ctx, "receiver-chat", domain.ConversationScopeSession, testProject, receiver, h.now()); err != nil {
				t.Fatal(err)
			}
			asleep := h.now()
			if applied, err := h.st.SetSessionHibernated(ctx, receiver, record.Revision, &asleep); err != nil || !applied {
				t.Fatalf("set hibernated = %v, %v", applied, err)
			}
			woke := make(chan struct{}, 1)
			h.svc.SetWakeCallback(func(context.Context, domain.SessionID) error {
				woke <- struct{}{}
				return nil
			})
			if _, err := h.svc.RelaySessionChatTurn(ports.WithParked(ctx), receiver, "please check", "brief-1",
				ports.MessageDeliveryOptions{SenderSessionID: string(testSession)}); err != nil {
				t.Fatal(err)
			}
			h.svc.SetOtherWriterCheck(func(context.Context, domain.SessionRecord, time.Time) (bool, bool) {
				return !wrote, wrote
			})
			before := conv.sendCallCount()

			if err := h.st.SettleOrphanedTurns(ctx, receiver, "", h.now()); err != nil {
				t.Fatal(err)
			}
			h.svc.WaitForUndeliveredNotices()

			if owed, err := h.st.ListUndeliveredMessagesOfSender(ctx, testSession); err != nil || len(owed) != 1 {
				t.Fatalf("owed = %+v, %v; want the note still owed", owed, err)
			}
			if got := notesIn(t, h.st, testSession); len(got) != 0 || conv.sendCallCount() != before {
				t.Fatalf("notes = %+v, provider sends = %d; want none", got, conv.sendCallCount()-before)
			}
			if wrote {
				// The check stopped a running agent to reload it, so it starts again.
				expectWake(t, woke)
			}
		})
	}
}

func TestNoNoteWithoutASenderThatCanHearIt(t *testing.T) {
	human := ports.ChatUserMessage{Text: "mine", Origin: domain.MessageOriginHuman}
	daemonOwn := ports.ChatUserMessage{Text: "a check failed", Origin: domain.MessageOriginAutomation}
	for name, message := range map[string]func(*testing.T, *harness, *noteBox) ports.ChatUserMessage{
		"the human":           func(*testing.T, *harness, *noteBox) ports.ChatUserMessage { return human },
		"Orchestrator itself": func(*testing.T, *harness, *noteBox) ports.ChatUserMessage { return daemonOwn },
		"the session itself": func(*testing.T, *harness, *noteBox) ports.ChatUserMessage {
			return relayed(testSession, "note to self")
		},
		"a worker's brief from the session that started it": func(t *testing.T, h *harness, _ *noteBox) ports.ChatUserMessage {
			return ports.ChatUserMessage{
				Text: "the brief", Origin: domain.MessageOriginHuman, ClientMessageID: domain.SessionBriefClientIDPrefix + "1",
				SenderSessionID: string(otherSession(t, h.st, "Builder", domain.SessionModeTUI)),
			}
		},
		"a sender that is gone": func(*testing.T, *harness, *noteBox) ports.ChatUserMessage {
			return relayed("p1-99", "hello")
		},
		"an archived sender": func(t *testing.T, h *harness, _ *noteBox) ports.ChatUserMessage {
			sender := otherSession(t, h.st, "Builder", domain.SessionModeTUI)
			record, _, err := h.st.GetSession(context.Background(), sender)
			if err != nil {
				t.Fatal(err)
			}
			record.IsTerminated = true
			if err := h.st.UpdateSession(context.Background(), record); err != nil {
				t.Fatal(err)
			}
			return relayed(sender, "hello")
		},
		"a sender being archived": func(t *testing.T, h *harness, box *noteBox) ports.ChatUserMessage {
			sender := otherSession(t, h.st, "Builder", domain.SessionModeTUI)
			box.archiving = []domain.SessionID{sender}
			return relayed(sender, "hello")
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			box := &noteBox{}
			h.svc.SetUndeliveredNotices(box.notices())
			queueBehindWork(t, h, message(t, h, box))

			stopChat(t, h.svc, testSession)
			startChat(t, nextDaemon(t, h.st, box, newFakeConversation()), testSession)

			if got := box.sent(); len(got) != 0 || len(notesIn(t, h.st, testSession)) != 0 {
				t.Fatalf("notes = %+v and %+v, want none", got, notesIn(t, h.st, testSession))
			}
		})
	}
}

func TestNoteAboutAnArchivedSessionDoesNotAskToSendAgain(t *testing.T) {
	for name, terminated := range map[string]bool{"being archived": false, "archived": true} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			box := &noteBox{}
			if !terminated {
				box.archiving = []domain.SessionID{testSession}
			}
			h.svc.SetUndeliveredNotices(box.notices())
			sender := otherSession(t, h.st, "Builder", domain.SessionModeTUI)
			queueBehindWork(t, h, relayed(sender, "please check"))
			nameReceiver(t, h.st, "Planner", terminated)

			stopChat(t, h.svc, testSession)

			got := box.sent()
			want := "Your message to [Planner](ao://sessions/p1/p1-1) was not delivered: the agent stopped first." +
				"\n\nYour message:\nplease check"
			if len(got) != 1 || got[0].text != want {
				t.Fatalf("notes = %+v, want %q", got, want)
			}
		})
	}
}

// A note has no sender, so losing it sets off no note about the note; the next
// start of its own chat sends it again, once.
func TestNoteLostWithItsSenderIsSentAgainAtTheNextStart(t *testing.T) {
	st := openStore(t)
	box := &noteBox{}
	receiverAgent, senderAgent := newFakeConversation(), newFakeConversation()
	senderAgent.turnSeq = 10
	svc := nextDaemon(t, st, box, receiverAgent, senderAgent)
	receiver := runChat(t, svc, st, testSession, receiverAgent)
	sender := otherSession(t, st, "Builder", domain.SessionModeChat)
	busy := runChat(t, svc, st, sender, senderAgent)
	queueBehindWork(t, busy)
	waiting := queueBehindWork(t, receiver, relayed(sender, "please check"))
	stopChat(t, svc, testSession)
	first := domain.UndeliveredNoticePrefix + waiting[0]
	if got := noteIDs(notesIn(t, st, sender)); !slices.Equal(got, []string{first}) {
		t.Fatalf("notes = %v, want %s waiting in the running sender's chat", got, first)
	}

	stopChat(t, svc, sender)

	if got := notesIn(t, st, sender); len(got) != 1 {
		t.Fatalf("notes after the sender stopped = %+v, want the closed one only", got)
	}
	again := []string{first, first + ":1"}
	for range 2 {
		fresh := newFakeConversation()
		fresh.turnSeq = 20
		next := nextDaemon(t, st, box, fresh)
		startChat(t, next, sender)
		if got := noteIDs(notesIn(t, st, sender)); !slices.Equal(got, again) {
			t.Fatalf("notes = %v, want %v", got, again)
		}
		next.StopAll(context.Background())
	}
}

// Notes wait behind each other like any messages, so five are at most two turns.
func TestFiveNotesReachTheSenderInAtMostTwoTurns(t *testing.T) {
	st := openStore(t)
	box := &noteBox{}
	receiverAgent, senderAgent := newFakeConversation(), newFakeConversation()
	senderAgent.turnSeq = 10
	svc := nextDaemon(t, st, box, receiverAgent, senderAgent)
	receiver := runChat(t, svc, st, testSession, receiverAgent)
	sender := otherSession(t, st, "Builder", domain.SessionModeChat)
	idle := runChat(t, svc, st, sender, senderAgent)
	var messages []ports.ChatUserMessage
	for i := range 5 {
		messages = append(messages, relayed(sender, fmt.Sprintf("brief %d", i)))
	}
	queueBehindWork(t, receiver, messages...)

	stopChat(t, svc, testSession)

	if got := notesIn(t, st, sender); len(got) != 5 {
		t.Fatalf("notes = %d, want 5", len(got))
	}
	if got := senderAgent.sendCallCount(); got != 1 {
		t.Fatalf("turns before the first note is done = %d, want 1", got)
	}
	senderAgent.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-11"})
	senderAgent.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-11",
		TurnState: domain.TurnStateCompleted})
	idle.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return senderAgent.sendCallCount() == 2
	})
	second := senderAgent.sentTexts()[1]
	for i := 1; i < 5; i++ {
		if !strings.Contains(second, fmt.Sprintf("brief %d", i)) {
			t.Fatalf("second turn = %q, want the other four notes", second)
		}
	}
}

// A terminal that cuts a long note still has to hear which message was lost.
func TestCutOffNoteIsSentAgainWithoutTheQuote(t *testing.T) {
	h := newHarness(t)
	box := &noteBox{}
	box.relay = func(_ context.Context, note sentNote) error {
		if strings.Contains(note.text, "Your message:") {
			return domain.ErrReportDeliveryTruncated
		}
		return nil
	}
	h.svc.SetUndeliveredNotices(box.notices())
	sender := otherSession(t, h.st, "Builder", domain.SessionModeTUI)
	waiting := queueBehindWork(t, h, relayed(sender, "a very long brief"))

	stopChat(t, h.svc, testSession)

	got := box.sent()
	if len(got) != 2 || got[1].id != domain.UndeliveredNoticePrefix+waiting[0]+":recovery" ||
		strings.Contains(got[1].text, "brief") || !strings.Contains(got[1].text, "was not delivered") {
		t.Fatalf("notes = %+v, want a short second note", got)
	}
}

// idleStore reports the first time the coordinator finds nothing to deliver.
type idleStore struct {
	*store.Store
	once sync.Once
	idle chan struct{}
}

func (s *idleStore) ListPendingReportSchedule(ctx context.Context, limit int64) ([]domain.ReportRecord, error) {
	pending, err := s.Store.ListPendingReportSchedule(ctx, limit)
	if len(pending) == 0 {
		s.once.Do(func() { close(s.idle) })
	}
	return pending, err
}

type submitted chan string

func (d submitted) Submit(_ context.Context, _ domain.SessionID, message, _ string) (string, error) {
	d <- message
	return "turn-again", nil
}

func (submitted) Interrupt(context.Context, domain.SessionID) error { return nil }

// Nobody else wakes a quiet coordinator when a close puts reports back, and the
// report's own message has no sender to tell.
func TestReportsPutBackByACloseAreDeliveredWithoutAnyOtherEvent(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	orchestrator, err := h.st.CreateSession(ctx, domain.SessionRecord{
		ProjectID: testProject, Kind: domain.KindOrchestrator, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
		Activity: domain.Activity{State: domain.ActivityIdle},
	})
	if err != nil {
		t.Fatal(err)
	}
	worker := otherSession(t, h.st, "Builder", domain.SessionModeChat)
	waiting := queueBehindWork(t, h, ports.ChatUserMessage{Text: "a report", Origin: domain.MessageOriginDaemon})
	now := time.Now().UTC()
	if _, err := h.st.CreateReport(ctx, domain.ReportRecord{
		ID: "report-1", SessionID: worker, ProjectID: testProject, State: domain.ReportCheckpoint, Note: "tests pass",
		CreatedAt: now, AvailableAt: now, DeliveryState: domain.ReportPending, RepeatCount: 1,
	}); err != nil {
		t.Fatal(err)
	}
	if claimed, err := h.st.ClaimPendingReportBatch(ctx, domain.ReportLane{ProjectID: testProject}, "claim", now); err != nil || len(claimed) != 1 {
		t.Fatalf("claimed = %+v, %v", claimed, err)
	}
	if _, err := h.st.AcknowledgeReportBatch(ctx, testProject, "claim", now, waiting[0]); err != nil {
		t.Fatal(err)
	}
	quiet := &idleStore{Store: h.st, idle: make(chan struct{})}
	delivered := make(submitted, 1)
	coordinator := reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: quiet, Delivery: delivered})
	h.svc.SetReportCoordinator(coordinator)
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

	stopChat(t, h.svc, testSession)

	select {
	case message := <-delivered:
		if !strings.Contains(message, "tests pass") {
			t.Fatalf("delivered = %q to %s, want the report", message, orchestrator.ID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the report put back by the close was not delivered")
	}
}
