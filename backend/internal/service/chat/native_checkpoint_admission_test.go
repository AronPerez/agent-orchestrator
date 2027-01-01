package chat_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/claudecode"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
	"github.com/aoagents/agent-orchestrator/backend/pkg/chatdriver/claudeacp"
)

type nativeCheckpointDriver struct {
	ports.ChatDriver
	verify func(context.Context, ports.NativeCheckpointRequest) (ports.NativeCheckpointBoundary, error)
}

func (d nativeCheckpointDriver) VerifyNativeCheckpoint(ctx context.Context, request ports.NativeCheckpointRequest) (ports.NativeCheckpointBoundary, error) {
	return d.verify(ctx, request)
}

func TestStartNativeCheckpointAdmission(t *testing.T) {
	sentinel := errors.New("native read failed")
	for _, test := range []struct {
		name                                  string
		verifyErr                             error
		wrongUUID, highWater, legacy, consent bool
		wantPass                              bool
	}{
		{name: "verified boundary", wantPass: true},
		{name: "verifier error before driver launch", verifyErr: sentinel},
		{name: "unsettled before driver launch", verifyErr: ports.ErrChatHistoryUnsettled},
		{name: "replayed wrong UUID", wrongUUID: true},
		{name: "AO high-water still enforced", highWater: true},
		{name: "legacy gate still enforced", legacy: true},
		{name: "legacy gate waived only by consent", legacy: true, consent: true, wantPass: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := newHarness(t)
			ctx := context.Background()
			if test.highWater {
				turnID := completeTurn(t, h, "earlier durable turn", "provider-turn-1")
				h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
					for _, turn := range s.Turns {
						if turn.ID == turnID && turn.State == domain.TurnStateCompleted {
							return true
						}
					}
					return false
				})
			}
			if err := h.svc.Stop(ctx, testSession); err != nil {
				t.Fatal(err)
			}
			rec, _, err := h.st.GetSession(ctx, testSession)
			if err != nil {
				t.Fatal(err)
			}
			rec.Metadata.NativeCheckpointEvidence = "owned evidence"
			rec.Metadata.ConversationCheckpointState = domain.ConversationCheckpointPrompt
			rec.Metadata.ConversationCheckpointGeneration = "source-launch"
			rec.Metadata.ConversationCheckpointNativeID = "thread-1"
			rec.Metadata.ConversationCheckpointUnsettled = true
			if test.legacy {
				rec.Metadata.ConversationCheckpointState = domain.ConversationCheckpointLegacy
				rec.Metadata.LatestUserPrompt = "legacy B"
			}
			if err := h.st.UpdateSession(ctx, rec); err != nil {
				t.Fatal(err)
			}
			verified, launched := false, false
			driver := nativeCheckpointDriver{
				ChatDriver: fakeDriver{resume: func(ports.ChatResumeConfig) (ports.ChatConversation, error) {
					if !verified {
						t.Error("launched before native verification")
					}
					launched = true
					nativeID := "native-B"
					if test.wrongUUID {
						nativeID = "native-A"
					}
					return &nativeHistoryConversation{fakeConversation: newFakeConversation(), events: []ports.ChatEvent{
						{Kind: ports.ChatEventTurnStarted, ProviderEventID: "start-B", ProviderTurnID: "turn-B"},
						{Kind: ports.ChatEventUserMessageCompleted, ProviderEventID: "user-B", ProviderTurnID: "turn-B", ProviderItemID: "user-B", NativeUserMessageID: nativeID, Text: "continue"},
						{Kind: ports.ChatEventMessageCompleted, ProviderEventID: "answer-B", ProviderTurnID: "turn-B", ProviderItemID: "answer-B", Text: "Done"},
						{Kind: ports.ChatEventTurnCompleted, ProviderEventID: "complete-B", ProviderTurnID: "turn-B", TurnState: domain.TurnStateRecovered},
					}}, nil
				}},
				verify: func(_ context.Context, request ports.NativeCheckpointRequest) (ports.NativeCheckpointBoundary, error) {
					if request.ProviderConversationID != "thread-1" || request.Evidence != rec.Metadata.NativeCheckpointEvidence {
						t.Errorf("wrong verification request: %+v", request)
					}
					verified = true
					return ports.NativeCheckpointBoundary{UserMessageID: "native-B", UserText: "continue", AssistantText: "Done"}, test.verifyErr
				},
			}
			svc := chatsvc.New(chatsvc.Options{Store: h.st, Sessions: h.st, Reader: fullSnapshotReader(h.st), Drivers: fakeRegistry{driver: driver}, Log: slog.New(slog.DiscardHandler), NewID: uuid.NewString})
			t.Cleanup(func() { _ = svc.Stop(context.Background(), testSession) })
			policy := domain.SessionInterfaceTransitionHistoryStrict
			if test.consent {
				policy = domain.SessionInterfaceTransitionHistoryProvider
			}
			// This deadline guards a stuck start, not admission latency.
			startCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			_, err = svc.Start(startCtx, chatsvc.StartConfig{
				SessionID: testSession, ProjectID: testProject, Harness: domain.HarnessCodex, WorkspacePath: t.TempDir(),
				ProviderConversationID: "thread-1", HistoryMode: ports.ChatHistoryRequired, HistoryPolicy: policy,
			})
			if (err == nil) != test.wantPass {
				t.Fatalf("Start error=%v", err)
			}
			if test.verifyErr != nil && launched {
				t.Fatal("launched despite verification failure")
			}
			if !verified {
				t.Fatal("native evidence was not verified")
			}
		})
	}
}

func TestResumeCompactedLegacyPrompt(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	rec, _, err := st.GetSession(ctx, testSession)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	rec.Harness = domain.HarnessClaudeCode
	rec.Metadata.ProviderConversationID = id
	rec.Metadata.ConversationCheckpointState = domain.ConversationCheckpointLegacy
	rec.Metadata.LatestUserPrompt = "show the test results"
	rec.Metadata.LatestUserPromptAt = time.Date(2026, 12, 28, 18, 43, 0, 0, time.UTC)
	if err := st.UpdateSession(ctx, rec); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	project := filepath.Join(dir, "projects", "scratch")
	if err := os.MkdirAll(project, 0o700); err != nil {
		t.Fatal(err)
	}
	transcript := `{"sessionId":"ID","uuid":"old","type":"user","promptId":"p0","timestamp":"2026-12-28T18:43:01Z","message":{"content":"show the test results"}}
{"sessionId":"ID","uuid":"boundary","type":"system","subtype":"compact_boundary","parentUuid":null,"logicalParentUuid":"old","timestamp":"2026-12-28T18:55:00Z"}
{"sessionId":"ID","uuid":"summary","type":"user","parentUuid":"boundary","promptId":"p0","isCompactSummary":true,"message":{"content":"This session is being continued from a previous conversation that ran out of context."}}
{"sessionId":"ID","uuid":"survivor","type":"user","parentUuid":"summary","promptId":"p1","message":{"content":"Earlier prompt"}}
{"sessionId":"ID","uuid":"answer","type":"assistant","parentUuid":"survivor","message":{"content":"Earlier answer","stop_reason":"end_turn"}}
`
	if err := os.WriteFile(filepath.Join(project, id+".jsonl"), []byte(strings.ReplaceAll(transcript, "ID", id)), 0o600); err != nil {
		t.Fatal(err)
	}
	verifier := claudeacp.New(claudecode.New(), nil, nil).(ports.NativeCheckpointVerifier)
	for _, scenario := range []string{"wrong ID", "wrong answer", "unrelated suffix", "mixed mismatch", "resume", "repeat"} {
		conv := checkpointRecoveryReplay()
		conv.providerConversationID = id
		conv.events[1].NativeUserMessageID = "survivor"
		rec.Metadata.LatestAssistantUpdate = ""
		switch scenario {
		case "wrong ID":
			conv.events[1].NativeUserMessageID = "other"
		case "wrong answer":
			conv.events[2].Text = "wrong"
		case "unrelated suffix":
			conv.events = append(conv.events, ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderEventID: "extra", ProviderTurnID: "other", TurnState: domain.TurnStateRecovered})
		case "mixed mismatch":
			rec.Metadata.LatestAssistantUpdate = "different answer"
		}
		if scenario == "mixed mismatch" || scenario == "resume" {
			if err := st.UpdateSession(ctx, rec); err != nil {
				t.Fatal(err)
			}
		}
		var replay ports.ChatConversation = conv
		timeout := 5 * time.Second
		if scenario == "resume" || scenario == "wrong ID" {
			initial := checkpointRecoveryReplay().events
			initial[1].NativeUserMessageID = "other"
			replay = &convergingHistoryConversation{fakeConversation: conv.fakeConversation, initialSettled: true, initialEvents: initial, events: conv.events}
			if scenario == "wrong ID" {
				timeout = time.Second
			}
		}
		driver := nativeCheckpointDriver{ChatDriver: fakeDriver{conv: replay}, verify: verifier.VerifyNativeCheckpoint}
		svc := chatsvc.New(chatsvc.Options{Store: st, Sessions: st, Reader: fullSnapshotReader(st), Drivers: fakeRegistry{driver: driver}, Log: slog.New(slog.DiscardHandler), NewID: uuid.NewString})
		startCtx, cancel := context.WithTimeout(ctx, timeout)
		_, err = svc.Start(startCtx, chatsvc.StartConfig{
			SessionID: testSession, ProjectID: testProject, Harness: rec.Harness, WorkspacePath: dir,
			Env: map[string]string{"CLAUDE_CONFIG_DIR": dir}, ProviderConversationID: id, HistoryMode: ports.ChatHistoryRequired,
		})
		cancel()
		if c, ok := replay.(*convergingHistoryConversation); ok {
			if reads, refreshes := c.historyAttempts(); reads != 1 || refreshes == 0 {
				t.Fatalf("%s: expected a refresh, got %d reads and %d refreshes: %v", scenario, reads, refreshes, err)
			}
		}
		if scenario != "resume" && scenario != "repeat" {
			if !ports.ChatHistoryMismatchOnlyUntrustedText(err) {
				t.Fatalf("%s: unexpected replay result: %v", scenario, err)
			}
			conversation, readErr := st.ConversationForSession(ctx, testSession)
			if readErr != nil {
				t.Fatal(readErr)
			}
			rows, readErr := st.LoadConversationSnapshot(ctx, conversation.ID)
			if readErr != nil || len(rows.Messages) != 0 || len(rows.Turns) != 0 {
				t.Fatalf("%s: imported rejected history: %v", scenario, readErr)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", scenario, err)
		}
		if err := svc.Stop(ctx, testSession); err != nil {
			t.Fatal(err)
		}
		conversation, err := st.ConversationForSession(ctx, testSession)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := st.LoadConversationSnapshot(ctx, conversation.ID)
		if err != nil || len(rows.Messages) != 2 || len(rows.Turns) != 1 {
			t.Fatalf("unexpected projection: turns=%d messages=%d err=%v", len(rows.Turns), len(rows.Messages), err)
		}
		after, _, err := st.GetSession(ctx, testSession)
		if err != nil || after.Metadata.LatestUserPrompt != rec.Metadata.LatestUserPrompt || !after.Metadata.LatestUserPromptAt.Equal(rec.Metadata.LatestUserPromptAt) {
			t.Fatalf("legacy checkpoint changed: %v", err)
		}
	}
}
