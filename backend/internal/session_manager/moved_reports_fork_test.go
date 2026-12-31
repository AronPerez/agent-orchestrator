package sessionmanager

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// settlingChat records what becomes of the reports in moved messages.
type settlingChat struct {
	*movedChat
	ended   func() bool
	settled []string
}

func (c *settlingChat) SettleMovedReports(_ context.Context, _ domain.SessionID, turnID, clientMessageID string, sent bool) error {
	c.settled = append(c.settled, fmt.Sprintf("%s back=%v sent=%v ended=%v", turnID, clientMessageID != "", sent, c.ended()))
	return nil
}

func newSettlingMove(t *testing.T) (*Manager, *moveStore, *settlingChat, domain.SessionRecord) {
	t.Helper()
	m, store, _, _ := newMoveManager(t)
	rec := store.sessions["mer-1"]
	rec.Mode = domain.SessionModeChat
	rec.Metadata.ProviderConversationID = "provider-1"
	store.sessions[rec.ID] = rec
	chat := &settlingChat{
		movedChat: &movedChat{recordingLauncher: &recordingLauncher{}, queue: []domain.SessionTransferMessage{
			{Text: "mine", SourceTurnID: "turn-1"}, {Text: "elsewhere", ForAgent: "other-agent", SourceTurnID: "turn-2"},
		}},
		ended: func() bool { return store.sessions[rec.ID].IsTerminated },
	}
	m.chat = chat
	return m, store, chat, rec
}

// A finished move settles its reports before the session ends here, which would
// have them wait again.
func TestAFinishedMoveKeepsItsReportsGivenBeforeTheSessionEnds(t *testing.T) {
	m, store, chat, rec := newSettlingMove(t)
	if _, err := m.PrepareTransfer(ctx, rec.ID, "trgiven000", toB, true); err != nil {
		t.Fatal(err)
	}
	done := toB
	done.SessionID = "web-9"
	if _, err := m.CommitTransfer(ctx, rec.ID, "trgiven000", done); err != nil {
		t.Fatal(err)
	}
	if err := m.WaitBackgroundWorkers(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"turn-1 back=false sent=true ended=false", "turn-2 back=true sent=false ended=true"}
	if !store.sessions[rec.ID].IsTerminated || !slices.Equal(chat.settled, want) {
		t.Fatalf("settled %q, want %q", chat.settled, want)
	}
}

// Messages keep the turn they were in the file across a restart, and a second
// move settles the one the chat already took back.
func TestAMoveSettlesReportsOfAMessageTheChatTookBack(t *testing.T) {
	m, _, chat, rec := newSettlingMove(t)
	stale := movedQueue{Key: "earlier", Messages: []domain.SessionTransferMessage{{Text: "first", SourceTurnID: "turn-0"}, {Text: "second", SourceTurnID: "turn-9"}}}
	if err := m.writeMovedQueue(rec.ID, stale); err != nil {
		t.Fatal(err)
	}
	chat.relayIDs = []string{stale.returnKey()}
	if _, err := m.holdChatForMove(ctx, rec, "tragain000", true); err != nil {
		t.Fatal(err)
	}
	queue, err := m.readMovedQueue(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	turns := []string{}
	for _, message := range queue.Messages {
		turns = append(turns, message.SourceTurnID)
	}
	if !slices.Equal(turns, []string{"turn-9", "turn-1", "turn-2"}) || !slices.Equal(chat.settled, []string{"turn-0 back=true sent=true ended=false"}) {
		t.Fatalf("saved turns %q, settled %q", turns, chat.settled)
	}
}
