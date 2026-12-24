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

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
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
		Send: func(ctx context.Context, to domain.SessionID, text, id string) error {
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

// otherSession adds a second chat session, a worker, to the store.
func otherSession(t *testing.T, st *store.Store, name string) domain.SessionID {
	t.Helper()
	record, err := st.CreateSession(context.Background(), domain.SessionRecord{
		ProjectID: testProject, Kind: domain.KindWorker, Harness: domain.HarnessCodex,
		Mode: domain.SessionModeChat, DisplayName: name,
	})
	if err != nil {
		t.Fatal(err)
	}
	return record.ID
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
		msg.ClientMessageID = fmt.Sprintf("waiting-%d", i)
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

// nextDaemon serves the same store with fresh agents, one per start.
func nextDaemon(t *testing.T, st *store.Store, box *noteBox, agents ...ports.ChatConversation) *chatsvc.Service {
	t.Helper()
	var ids atomic.Int32
	svc := chatsvc.New(chatsvc.Options{
		Store: st, Reader: fullSnapshotReader(st), Sessions: st,
		Drivers: fakeRegistry{driver: &sequenceDriver{conversations: agents}},
		Log:     slog.New(slog.DiscardHandler),
		NewID:   func() string { return fmt.Sprintf("next-%d", ids.Add(1)) },
	})
	svc.SetUndeliveredNotices(box.notices())
	t.Cleanup(func() {
		svc.WaitForUndeliveredNotices()
		svc.StopAll(context.Background())
	})
	return svc
}

func startChat(t *testing.T, svc *chatsvc.Service, id domain.SessionID) {
	t.Helper()
	if _, err := svc.Start(context.Background(), chatsvc.StartConfig{
		SessionID: id, ProjectID: testProject, Harness: domain.HarnessCodex, WorkspacePath: t.TempDir(),
	}); err != nil {
		t.Fatalf("Start %s: %v", id, err)
	}
	svc.WaitForUndeliveredNotices()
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
	sender := otherSession(t, h.st, "Builder")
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
	ctrl, err := first.Start(context.Background(), chatsvc.StartConfig{
		SessionID: testSession, ProjectID: testProject, Harness: domain.HarnessCodex, WorkspacePath: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	sender := otherSession(t, st, "Builder")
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
	sender := otherSession(t, h.st, "Builder")
	queueBehindWork(t, h, relayed(sender, "please check"))
	h.svc.StopAll(context.Background())
	h.svc.WaitForUndeliveredNotices()
	if got := box.sent(); len(got) != 0 {
		t.Fatalf("notes during shutdown = %+v", got)
	}

	startChat(t, nextDaemon(t, h.st, box, newFakeConversation()), sender)

	if got := box.sent(); len(got) != 1 || got[0].to != sender {
		t.Fatalf("notes = %+v, want one to %s", got, sender)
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
		"a sender that is gone": func(*testing.T, *harness, *noteBox) ports.ChatUserMessage {
			return relayed("p1-99", "hello")
		},
		"an archived sender": func(t *testing.T, h *harness, _ *noteBox) ports.ChatUserMessage {
			sender := otherSession(t, h.st, "Builder")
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
			sender := otherSession(t, h.st, "Builder")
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

			if got := box.sent(); len(got) != 0 {
				t.Fatalf("notes = %+v, want none", got)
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
			sender := otherSession(t, h.st, "Builder")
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

// A note has no sender, so losing it cannot set off another one.
func TestUndeliveredNoteSetsOffNoFurtherNote(t *testing.T) {
	st := openStore(t)
	box := &noteBox{}
	receiverAgent, senderAgent := newFakeConversation(), newFakeConversation()
	senderAgent.turnSeq = 10
	svc := nextDaemon(t, st, box, receiverAgent, senderAgent)
	start := func(id domain.SessionID, agent *fakeConversation) *harness {
		ctrl, err := svc.Start(context.Background(), chatsvc.StartConfig{
			SessionID: id, ProjectID: testProject, Harness: domain.HarnessCodex, WorkspacePath: t.TempDir(),
		})
		if err != nil {
			t.Fatal(err)
		}
		return &harness{st: st, ctrl: ctrl, conv: agent}
	}
	receiver := start(testSession, receiverAgent)
	sender := otherSession(t, st, "Builder")
	busy := start(sender, senderAgent)
	queueBehindWork(t, busy)
	box.relay = func(ctx context.Context, note sentNote) error {
		_, err := svc.RelaySessionChatTurn(ctx, note.to, note.text, note.id, ports.MessageDeliveryOptions{})
		return err
	}
	queueBehindWork(t, receiver, relayed(sender, "please check"))
	stopChat(t, svc, testSession)
	busy.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return slices.ContainsFunc(s.Messages, func(m domain.ConversationMessage) bool {
			return strings.Contains(m.Text, "was not delivered")
		})
	})

	stopChat(t, svc, sender)

	if got := box.sent(); len(got) != 1 {
		t.Fatalf("notes = %+v, want the first one only", got)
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
	sender := otherSession(t, h.st, "Builder")
	waiting := queueBehindWork(t, h, relayed(sender, "a very long brief"))

	stopChat(t, h.svc, testSession)

	got := box.sent()
	if len(got) != 2 || got[1].id != domain.UndeliveredNoticePrefix+waiting[0]+":recovery" ||
		strings.Contains(got[1].text, "brief") || !strings.Contains(got[1].text, "was not delivered") {
		t.Fatalf("notes = %+v, want a short second note", got)
	}
}
