package lifecycle

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestStopFromAnOldThreadDoesNotAnswerTheCurrentTurn(t *testing.T) {
	at := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	store := &turnRecordingStore{fakeStore: newFakeStore()}
	store.sessions["s-1"] = domain.SessionRecord{ID: "s-1", Harness: domain.HarnessCodex, Mode: domain.SessionModeTUI,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: at},
		Metadata: domain.SessionMetadata{RuntimeLaunchID: "launch", AgentSessionID: "new-thread", AgentSessionIDLaunchID: "launch", NativeIdentityObservedAt: at}}
	manager := New(store, nil)
	if err := manager.ApplyActivitySignal(context.Background(), "s-1", ports.ActivitySignal{
		Event: "user-prompt-submit", Valid: true, State: domain.ActivityActive, LaunchID: "launch",
		AgentSessionID: "new-thread", Timestamp: at.Add(time.Second), LatestUserPrompt: "implement the new task",
		TurnUserRequest: "implement the new task", ProviderTurnID: "new-turn",
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.ApplyActivitySignal(context.Background(), "s-1", ports.ActivitySignal{
		Event: "stop", Valid: true, State: domain.ActivityIdle, LaunchID: "launch",
		AgentSessionID: "old-thread", Timestamp: at.Add(-time.Second), LatestAssistantUpdate: "old task complete",
		FinalAssistantMessage: "old task complete", ProviderTurnID: "old-turn",
	}); err != nil {
		t.Fatal(err)
	}
	want := []string{"request:codex:new-thread:implement the new task"}
	if !reflect.DeepEqual(store.calls, want) {
		t.Fatalf("rejected old-thread stop answered the current thread: got %q; want %q", store.calls, want)
	}
}

func TestStopFromAnOldThreadLeavesTheStoredTerminalHistoryAlone(t *testing.T) {
	at := time.Date(2026, 10, 20, 10, 0, 0, 0, time.UTC)
	ctx := context.Background()
	store := sqlitetest.MustOpen(t)
	if err := store.UpsertProject(ctx, domain.ProjectRecord{ID: "terminal-review", Path: t.TempDir(), RegisteredAt: at}); err != nil {
		t.Fatal(err)
	}
	rec, err := store.CreateSession(ctx, domain.SessionRecord{ProjectID: "terminal-review", Kind: domain.KindWorker,
		Harness: domain.HarnessCodex, Mode: domain.SessionModeTUI, CreatedAt: at, UpdatedAt: at,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: at},
		Metadata: domain.SessionMetadata{RuntimeLaunchID: "launch", AgentSessionID: "new-thread", AgentSessionIDLaunchID: "launch", NativeIdentityObservedAt: at}})
	if err != nil {
		t.Fatal(err)
	}
	manager := New(store, nil)
	if err := manager.ApplyActivitySignal(ctx, rec.ID, ports.ActivitySignal{
		Event: "user-prompt-submit", Valid: true, State: domain.ActivityActive, LaunchID: "launch",
		AgentSessionID: "new-thread", Timestamp: at.Add(time.Second), LatestUserPrompt: "implement the new task",
		TurnUserRequest: "implement the new task", ProviderTurnID: "new-turn",
	}); err != nil {
		t.Fatal(err)
	}
	if err := manager.ApplyActivitySignal(ctx, rec.ID, ports.ActivitySignal{
		Event: "stop", Valid: true, State: domain.ActivityIdle, LaunchID: "launch",
		AgentSessionID: "old-thread", Timestamp: at.Add(-time.Second), LatestAssistantUpdate: "old task complete",
		FinalAssistantMessage: "old task complete", ProviderTurnID: "old-turn",
	}); err != nil {
		t.Fatal(err)
	}
	turns, err := store.ListTerminalTurns(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 1 || turns[0].UserRequest != "implement the new task" || turns[0].AgentResponse != "" {
		t.Fatalf("rejected stop corrupted handoff history: %+v", turns)
	}
}

func TestASessionsDeliveryIsKeptAsATurnWhenNoTurnIsOpen(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	store := sqlitetest.MustOpen(t)
	if err := store.UpsertProject(ctx, domain.ProjectRecord{ID: "terminal-goals", Path: t.TempDir(), RegisteredAt: at}); err != nil {
		t.Fatal(err)
	}
	rec, err := store.CreateSession(ctx, domain.SessionRecord{ProjectID: "terminal-goals", Kind: domain.KindOrchestrator,
		Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeTUI, CreatedAt: at, UpdatedAt: at,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: at},
		Metadata: domain.SessionMetadata{RuntimeLaunchID: "launch", AgentSessionID: "thread", AgentSessionIDLaunchID: "launch", NativeIdentityObservedAt: at}})
	if err != nil {
		t.Fatal(err)
	}
	manager := New(store, nil)
	seconds := 0
	apply := func(sig ports.ActivitySignal) {
		t.Helper()
		sig.AgentSessionID, sig.LaunchID, sig.Valid = "thread", "launch", true
		if sig.Timestamp.IsZero() {
			seconds++
			sig.Timestamp = at.Add(time.Duration(seconds) * time.Second)
		}
		if err := manager.ApplyActivitySignal(ctx, rec.ID, sig); err != nil {
			t.Fatal(err)
		}
	}
	typed := func(text string) {
		apply(ports.ActivitySignal{Event: "user-prompt-submit", State: domain.ActivityActive, LatestUserPrompt: text, TurnUserRequest: text,
			ConversationCheckpointOrigin: domain.ConversationCheckpointOriginHuman})
	}
	delivered := func(id, text string) ports.ActivitySignal {
		seconds++
		return ports.ActivitySignal{Event: "user-prompt-submit", State: domain.ActivityActive, TurnUserRequest: text, CoordinationID: id,
			ConversationCheckpointOrigin: domain.ConversationCheckpointOriginCoordination, Timestamp: at.Add(time.Duration(seconds) * time.Second)}
	}
	stop := func(text string) {
		apply(ports.ActivitySignal{Event: "stop", State: domain.ActivityIdle, FinalAssistantMessage: text})
	}
	latestPrompt := func() string {
		t.Helper()
		got, _, err := store.GetSession(ctx, rec.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Metadata.LatestUserPrompt
	}

	typed("the person's request")
	stop("the person's answer")
	goal := delivered("session-send:1", "[from repo-2] the goal")
	apply(goal)
	// The hook sends the same signal again when the daemon answered busy.
	apply(goal)
	stop("the goal is done")
	if got := latestPrompt(); got != "the person's request" {
		t.Fatalf("latest user prompt = %q, want the person's", got)
	}
	// A message that arrives while a turn is open ends that turn's record, as before.
	typed("the next request")
	apply(delivered("session-send:2", "[from repo-3] a note"))
	stop("the next answer")

	turns, err := store.ListTerminalTurns(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	var got [][2]string
	for _, turn := range turns {
		got = append(got, [2]string{turn.UserRequest, turn.AgentResponse})
	}
	want := [][2]string{
		{"the person's request", "the person's answer"},
		{"[from repo-2] the goal", "the goal is done"},
		{"the next request", ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("terminal history = %q, want %q", got, want)
	}
}

func TestDelayedStopFromAnEarlierTurnOnTheSameThreadDoesNotAnswerTheNextOne(t *testing.T) {
	ctx := context.Background()
	at := time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)
	store := sqlitetest.MustOpen(t)
	if err := store.UpsertProject(ctx, domain.ProjectRecord{ID: "terminal-turns", Path: t.TempDir(), RegisteredAt: at}); err != nil {
		t.Fatal(err)
	}
	rec, err := store.CreateSession(ctx, domain.SessionRecord{ProjectID: "terminal-turns", Kind: domain.KindWorker,
		Harness: domain.HarnessCodex, Mode: domain.SessionModeTUI, CreatedAt: at, UpdatedAt: at,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: at},
		Metadata: domain.SessionMetadata{RuntimeLaunchID: "launch", AgentSessionID: "thread", AgentSessionIDLaunchID: "launch", NativeIdentityObservedAt: at}})
	if err != nil {
		t.Fatal(err)
	}
	manager := New(store, nil)
	signal := func(event, turn, text string, seconds int) {
		t.Helper()
		sig := ports.ActivitySignal{Event: event, ProviderTurnID: turn, AgentSessionID: "thread", LaunchID: "launch",
			Timestamp: at.Add(time.Duration(seconds) * time.Second), Valid: true}
		if event == "user-prompt-submit" {
			sig.State, sig.LatestUserPrompt, sig.TurnUserRequest = domain.ActivityActive, text, text
		} else {
			sig.State, sig.FinalAssistantMessage = domain.ActivityIdle, text
		}
		if err := manager.ApplyActivitySignal(ctx, rec.ID, sig); err != nil {
			t.Fatal(err)
		}
	}
	signal("user-prompt-submit", "turn-1", "FIRST REQUEST", 1)
	signal("stop", "turn-1", "FIRST ANSWER", 2)
	signal("user-prompt-submit", "turn-2", "SECOND REQUEST", 3)
	// The first turn's Stop is delivered again, after the second prompt.
	signal("stop", "turn-1", "FIRST ANSWER", 2)
	signal("stop", "turn-2", "SECOND ANSWER", 4)
	turns, err := store.ListTerminalTurns(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 2 || turns[1].UserRequest != "SECOND REQUEST" || turns[1].AgentResponse != "SECOND ANSWER" {
		t.Fatalf("terminal history = %+v; want the second request answered by its own Stop", turns)
	}
}
