package chat_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

const briefText = "Sort the sample invoices by date."

type queuedBriefRun struct {
	delivered string
	start     domain.TurnStart
	engaged   bool
	messages  []domain.ConversationMessage
}

// runQueuedBrief queues a worker's brief while its chat is being set up, with a
// person's message behind it when followUp is set, then starts the agent and
// releases everything waiting as one turn, as a restart does.
func runQueuedBrief(t *testing.T, fromSession bool, followUp string) queuedBriefRun {
	t.Helper()
	st, id := openProvisioningStore(t, domain.SessionProvisionProvisioning)
	ctx := context.Background()
	sender := otherSession(t, st, "Builder", domain.SessionModeChat)
	agent := newFakeConversation()
	next := 0
	svc := chatsvc.New(chatsvc.Options{
		Store: st, Sessions: st, Reader: fullSnapshotReader(st),
		Drivers: fakeRegistry{driver: fakeDriver{conv: agent}},
		Log:     slog.New(slog.DiscardHandler),
		DataDir: t.TempDir(),
		NewID: func() string {
			next++
			return fmt.Sprintf("brief-run-%d", next)
		},
	})
	t.Cleanup(func() { _ = svc.Stop(context.Background(), id) })

	briefCtx := ctx
	if fromSession {
		briefCtx = ports.WithBriefSender(ctx, sender)
	}
	if _, err := svc.QueueUserMessage(briefCtx, id, ports.ChatUserMessage{
		Text: briefText, Origin: domain.MessageOriginHuman, SpawnOpeningPrompt: true,
	}); err != nil {
		t.Fatalf("queue brief: %v", err)
	}
	if followUp != "" {
		if _, err := svc.QueueUserMessage(ctx, id, ports.ChatUserMessage{Text: followUp, Origin: domain.MessageOriginHuman}); err != nil {
			t.Fatalf("queue follow-up: %v", err)
		}
	}
	if _, err := svc.Start(ctx, chatsvc.StartConfig{
		SessionID: id, ProjectID: testProject, Kind: domain.KindWorker,
		Harness: domain.HarnessCodex, WorkspacePath: t.TempDir(),
		ControllerReady: func(chatsvc.StartResult) (chatsvc.ControllerCommit, error) {
			return chatsvc.ControllerCommit{}, nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := svc.ReleaseQueued(ctx, id); err != nil {
		t.Fatalf("drain: %v", err)
	}
	sent := agent.sentMessages()
	if len(sent) != 1 {
		t.Fatalf("agent received %d messages, want one", len(sent))
	}
	snapshot, err := svc.Snapshot(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var providerTurnID string
	for _, turn := range snapshot.Turns {
		if turn.State == domain.TurnStateRunning {
			providerTurnID = turn.ProviderTurnID
		}
	}
	start, found, err := st.TurnStart(ctx, snapshot.Conversation.ID, providerTurnID)
	if err != nil || !found {
		t.Fatalf("turn start = %v, %v", found, err)
	}
	record, _, err := st.GetSession(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return queuedBriefRun{
		delivered: sent[0].Text, start: start,
		engaged: !record.Metadata.EngagedAt.IsZero(), messages: snapshot.Messages,
	}
}

func TestQueuedSessionBriefReachesTheAgentAsAnyBrief(t *testing.T) {
	for name, followUp := range map[string]string{
		"alone":                     "",
		"with a person's follow-up": "Skip the drafts.",
	} {
		t.Run(name, func(t *testing.T) {
			plain := runQueuedBrief(t, false, followUp)
			fromSession := runQueuedBrief(t, true, followUp)

			if fromSession.delivered != plain.delivered {
				t.Fatalf("agent received\n%s\nwant what it receives for a person's brief\n%s", fromSession.delivered, plain.delivered)
			}
			brief := fromSession.messages[0]
			if brief.Text != briefText || !domain.IsSessionBrief(brief.ClientMessageID) || brief.SenderSessionID == "" {
				t.Fatalf("brief row = %+v, want it marked as the session's", brief)
			}
			// Only what a person wrote is waited on, and counts as their latest visit.
			wantUser := followUp != ""
			if fromSession.start.UserSent() != wantUser || fromSession.engaged != wantUser {
				t.Fatalf("user sent = %v, engaged = %v, want %v for both", fromSession.start.UserSent(), fromSession.engaged, wantUser)
			}
		})
	}
}

// startSessionBrief starts a running chat's opening brief as the background-free
// spawn does, on behalf of another session.
func startSessionBrief(t *testing.T, h *harness, text string) (domain.SessionID, string) {
	t.Helper()
	sender := otherSession(t, h.st, "Builder", domain.SessionModeChat)
	turnID, err := h.svc.StartChatTurn(ports.WithBriefSender(context.Background(), sender), testSession, text, ports.PromptSender{SessionID: sender}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return sender, turnID
}

func TestSessionBriefIsNotSpilledForCodex(t *testing.T) {
	h := newHarnessForHarness(t, domain.HarnessCodex)
	startSessionBrief(t, h, briefText)
	if sent := h.conv.sentMessages(); len(sent) != 1 || sent[0].Text != briefText {
		t.Fatalf("agent received %+v, want the brief as written", sent)
	}
}

func TestSessionBriefStillNamesASharedSkill(t *testing.T) {
	h := newHarness(t)
	shareSkills(t, h, shareSkill(t, "deploy", "Ship it with ./ship.sh"))
	startSessionBrief(t, h, "/deploy to staging")
	sent := h.conv.sentMessages()
	if len(sent) != 1 || !strings.HasPrefix(sent[0].Text, "Use the \"deploy\" skill.\n\nto staging\n\n<user_skill name=\"deploy\"") {
		t.Fatalf("agent received %+v, want the skill's instructions", sent)
	}
}

func TestSessionBriefIsRetriedAfterAUsageLimitAsAnyBrief(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	sender, turnID := startSessionBrief(t, h, briefText)
	source, err := h.st.TurnByID(ctx, turnID)
	if err != nil {
		t.Fatal(err)
	}
	h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: source.ProviderTurnID,
		TurnState: domain.TurnStateFailed, Err: errors.New(timedUsageLimit)})
	failedTurnSnapshot(t, h, turnID)
	if err := h.svc.SetTurnAutoResume(ctx, testSession, turnID, true); err != nil {
		t.Fatal(err)
	}
	h.advance(time.Minute)
	if err := h.svc.ResumeUsageLimitedTurns(ctx); err != nil {
		t.Fatal(err)
	}
	sent := h.conv.sentMessages()
	if len(sent) != 2 || sent[1].Text != briefText {
		t.Fatalf("agent received %+v, want the brief sent again as written", sent)
	}
	snapshot, err := h.svc.Snapshot(ctx, testSession)
	if err != nil {
		t.Fatal(err)
	}
	resent := snapshot.Messages[len(snapshot.Messages)-1]
	if resent.Text != briefText || !domain.IsSessionBrief(resent.ClientMessageID) ||
		resent.SenderSessionID != string(sender) || resent.SenderDisplayName != "Builder" {
		t.Fatalf("resent row = %+v, want it still marked as the session's", resent)
	}
}

// The reply shows a brief as the sending session's message, so its turn has to
// count as one an event started: that is what keeps "Retry this turn" offered.
func TestSessionBriefTurnCanBeRetriedAsAnEventTurn(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	_, turnID := startSessionBrief(t, h, briefText)
	source, err := h.st.TurnByID(ctx, turnID)
	if err != nil {
		t.Fatal(err)
	}
	h.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: source.ProviderTurnID,
		TurnState: domain.TurnStateFailed, Err: errors.New("request timed out")})
	full := failedTurnSnapshot(t, h, turnID)
	page, err := h.st.LoadConversationSnapshotPage(ctx, h.ctrl.ConversationID(), 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	for name, snapshot := range map[string]store.ConversationSnapshot{"full": full, "page": page} {
		turn, found := turnByID(snapshot, turnID)
		// The human fact stays: a usage limit and a refused login are offered on it.
		if !found || !turn.HasEventPrompt || !turn.HasHumanPrompt {
			t.Fatalf("%s snapshot: event = %v, human = %v, found = %v, want both facts",
				name, turn.HasEventPrompt, turn.HasHumanPrompt, found)
		}
	}
}

func TestQueuedSessionBriefSentIntoARunningTurnKeepsItsSender(t *testing.T) {
	h, provider := steerHarness(t)
	sender, turnID := startSessionBrief(t, h, briefText)

	if _, err := h.svc.PromoteQueuedTurn(context.Background(), testSession, turnID); err != nil {
		t.Fatalf("PromoteQueuedTurn: %v", err)
	}
	if steers := provider.steers(); len(steers) != 1 || steers[0].msg.Text != briefText {
		t.Fatalf("steered = %+v, want the brief as written", steers)
	}

	snapshot := h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool { return len(steerMarkers(s)) == 1 })
	var detail struct {
		Text              string `json:"text"`
		ClientMessageID   string `json:"clientMessageId"`
		SenderSessionID   string `json:"senderSessionId"`
		SenderProjectID   string `json:"senderProjectId"`
		SenderDisplayName string `json:"senderDisplayName"`
	}
	if err := json.Unmarshal(steerMarkers(snapshot)[0].activity.Detail, &detail); err != nil {
		t.Fatalf("decode steer detail: %v", err)
	}
	if detail.Text != briefText || !domain.IsSessionBrief(detail.ClientMessageID) || detail.SenderSessionID != string(sender) ||
		detail.SenderProjectID != string(testProject) || detail.SenderDisplayName != "Builder" {
		t.Fatalf("steer entry = %+v, want the brief with its sender", detail)
	}
}
