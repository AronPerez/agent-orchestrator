package chat_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

var laptopSession = ports.RemoteSender{
	Name: "repo-2 on laptop",
	Host: domain.SenderHost{HostID: "h_laptop", SessionID: "repo-2", ProjectID: "repo"},
}

func checkLaptopBrief(t *testing.T, got domain.ConversationMessage) {
	t.Helper()
	if got.Text != briefText || got.Origin != domain.MessageOriginHuman || !domain.IsSessionBrief(got.ClientMessageID) ||
		!got.AuthoredByUser || got.SenderSessionID != "" || got.SenderDisplayName != laptopSession.Name || got.SenderHost != laptopSession.Host {
		t.Fatalf("brief row = %+v, want it marked as the other computer's session's", got)
	}
}

func TestBriefFromAnotherComputerNamesItsSession(t *testing.T) {
	h := newHarness(t)
	ctx := ports.WithRemoteBriefSender(context.Background(), laptopSession)
	turnID, err := h.svc.StartChatTurn(ctx, testSession, briefText, ports.PromptSender{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if sent := h.conv.sentMessages(); len(sent) != 1 || sent[0].Text != briefText || sent[0].SenderDisplayName != "" || sent[0].SenderHost != (domain.SenderHost{}) {
		t.Fatalf("agent received %+v, want the brief as written", sent)
	}
	snapshot, err := h.svc.Snapshot(ctx, testSession)
	if err != nil {
		t.Fatal(err)
	}
	checkLaptopBrief(t, snapshot.Messages[0])

	source, err := h.st.TurnByID(ctx, turnID)
	if err != nil {
		t.Fatal(err)
	}
	h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: source.ProviderTurnID,
		TurnState: domain.TurnStateFailed, Err: errors.New("request timed out")})
	failedTurnSnapshot(t, h, turnID)
	if _, err := h.svc.RetryTurn(context.Background(), testSession, turnID); err != nil {
		t.Fatal(err)
	}
	if snapshot, err = h.svc.Snapshot(ctx, testSession); err != nil {
		t.Fatal(err)
	}
	checkLaptopBrief(t, snapshot.Messages[len(snapshot.Messages)-1])
}

func TestBriefFromAnotherComputerSentIntoARunningTurnKeepsItsSender(t *testing.T) {
	h, provider := steerHarness(t)
	ctx := context.Background()
	turnID, err := h.svc.StartChatTurn(ports.WithRemoteBriefSender(ctx, laptopSession), testSession, briefText, ports.PromptSender{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.svc.PromoteQueuedTurn(ctx, testSession, turnID); err != nil {
		t.Fatal(err)
	}
	if steers := provider.steers(); len(steers) != 1 || steers[0].msg.Text != briefText {
		t.Fatalf("steered = %+v, want the brief as written", steers)
	}
	snapshot := h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return len(steerMarkers(s)) == 1 })
	var detail struct {
		SenderDisplayName string            `json:"senderDisplayName"`
		SenderHost        domain.SenderHost `json:"senderHost"`
	}
	if err := json.Unmarshal(steerMarkers(snapshot)[0].activity.Detail, &detail); err != nil {
		t.Fatal(err)
	}
	if detail.SenderDisplayName != laptopSession.Name || detail.SenderHost != laptopSession.Host {
		t.Fatalf("steer entry = %+v, want the other computer's session", detail)
	}
}

func TestOnlyTheOpeningBriefTakesTheOtherComputersName(t *testing.T) {
	h := newHarness(t)
	ctx := ports.WithRemoteBriefSender(context.Background(), laptopSession)
	if _, err := h.svc.Send(ctx, testSession, ports.ChatUserMessage{Text: "later", Origin: domain.MessageOriginHuman}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := h.svc.Snapshot(ctx, testSession)
	if err != nil {
		t.Fatal(err)
	}
	if got := snapshot.Messages[0]; got.SenderDisplayName != "" || got.SenderHost != (domain.SenderHost{}) || got.ClientMessageID != "" {
		t.Fatalf("later message = %+v, want no sender", got)
	}
}
