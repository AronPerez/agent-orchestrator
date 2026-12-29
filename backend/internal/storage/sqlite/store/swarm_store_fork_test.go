package store_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A goal can move to a newer orchestrator. The chat it was sent to still lists it.
func TestSwarmsOfAChatIncludeAGoalThatMovedOn(t *testing.T) {
	s, ctx, at := newTestStore(t), context.Background(), time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	seedProject(t, s, "shop")
	newChat := func() domain.SessionID {
		record := sampleRecord("shop")
		record.Kind, record.Mode = domain.KindOrchestrator, domain.SessionModeChat
		created, err := s.CreateSession(ctx, record)
		if err != nil {
			t.Fatalf("create session: %v", err)
		}
		return created.ID
	}
	first, newer := newChat(), newChat()
	conversation, err := s.CreateConversation(ctx, "conv", domain.ConversationScopeSession, "shop", first, at)
	if err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	goal := domain.ConversationMessage{
		ID: "message", Role: domain.MessageRoleUser, Origin: domain.MessageOriginHuman, Text: "ship it",
		ClientMessageID: domain.GoalMessageIDPrefix + "one",
	}
	if _, err := s.AppendUserMessage(ctx, conversation.ID, first, "generation", goal, "turn", at); err != nil {
		t.Fatalf("send the goal: %v", err)
	}
	swarms, err := s.ListSwarms(ctx, domain.SwarmFilter{})
	if err != nil || len(swarms) != 1 {
		t.Fatalf("list swarms = %d, %v", len(swarms), err)
	}
	moved := swarms[0]
	moved.RecipientSessionID = newer
	if _, err := s.SaveSwarm(ctx, moved, moved.State, nil, 0); err != nil {
		t.Fatalf("move the goal: %v", err)
	}

	for _, chat := range []domain.SessionID{first, newer} {
		filter := domain.SwarmFilter{SessionID: chat}
		listed, err := s.ListSwarms(ctx, filter)
		if err != nil {
			t.Fatalf("list swarms of %s: %v", chat, err)
		}
		total, err := s.CountSwarms(ctx, filter)
		if err != nil {
			t.Fatalf("count swarms of %s: %v", chat, err)
		}
		if len(listed) != 1 || total != 1 {
			t.Fatalf("swarms of %s = %d listed, %d counted, want the moved goal", chat, len(listed), total)
		}
	}
}

// A delete saves its copy on a deadline, which the wait for the writer obeys.
func TestSavingASwarmStopsWaitingForTheWriterWithItsContext(t *testing.T) {
	s := newTestStore(t)
	for name, save := range map[string]func(context.Context) error{
		"a reading": func(ctx context.Context) error {
			_, err := s.SaveSwarm(ctx, domain.Swarm{ID: "one"}, domain.SwarmOpen, nil, 0)
			return err
		},
		"a copy": func(ctx context.Context) error { return s.SaveSwarmWorkers(ctx, "one", nil) },
	} {
		t.Run(name, func(t *testing.T) {
			release := s.HoldWriterForTest()
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			saved := make(chan error, 1)
			go func() { saved <- save(ctx) }()
			select {
			case err := <-saved:
				release()
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("save while the writer is held = %v", err)
				}
			case <-time.After(3 * time.Second):
				release()
				<-saved
				t.Fatal("the save waited for the writer past its deadline")
			}
		})
	}
}

// Stored times are text with trailing zeros trimmed: a whole second and a
// fraction of one must still be ordered by the clock.
func TestSwarmOpenRequestsNameTheTurnThatStartedLast(t *testing.T) {
	s, ctx, at := newTestStore(t), context.Background(), time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	seedProject(t, s, "shop")
	record := sampleRecord("shop")
	record.Kind, record.Mode = domain.KindOrchestrator, domain.SessionModeChat
	session, err := s.CreateSession(ctx, record)
	if err != nil {
		t.Fatalf("create session: %v", err)
	}
	conversation, err := s.CreateConversation(ctx, "conv", domain.ConversationScopeSession, "shop", session.ID, at)
	if err != nil {
		t.Fatalf("create conversation: %v", err)
	}
	for _, turn := range []struct {
		id      string
		started time.Time
	}{{"whole", at}, {"half", at.Add(500 * time.Millisecond)}} {
		message := domain.ConversationMessage{ID: "message-" + turn.id, Role: domain.MessageRoleUser, Origin: domain.MessageOriginHuman, Text: turn.id}
		if _, err := s.AppendUserMessage(ctx, conversation.ID, session.ID, "generation", message, turn.id, at); err != nil {
			t.Fatalf("send %s: %v", turn.id, err)
		}
		if err := s.MarkTurnDispatching(ctx, turn.id); err != nil {
			t.Fatalf("dispatch %s: %v", turn.id, err)
		}
		if err := s.BindTurnToProvider(ctx, turn.id, "provider-"+turn.id, turn.started); err != nil {
			t.Fatalf("start %s: %v", turn.id, err)
		}
		if err := s.SettleTurnByID(ctx, turn.id, domain.TurnStateCompleted, "", at.Add(time.Minute)); err != nil {
			t.Fatalf("end %s: %v", turn.id, err)
		}
	}
	for i, after := range []time.Duration{-time.Second, 250 * time.Millisecond, 750 * time.Millisecond, time.Second} {
		id := fmt.Sprintf("ask-%d", i)
		if err := s.UpsertActivity(ctx, conversation.ID, "", domain.ConversationActivity{
			ID: id, ProviderItemID: id, RequestID: id, Kind: domain.ActivityKindUserInput,
			Status: domain.ActivityStatusPending, Summary: "which?", Detail: []byte(`{}`),
		}, at.Add(after)); err != nil {
			t.Fatalf("ask %s: %v", id, err)
		}
	}
	open, err := s.SwarmOpenRequests(ctx, conversation.ID)
	var got []string
	for _, request := range open {
		got = append(got, request.AskedIn)
	}
	if want := []string{"", "whole", "half", "half"}; err != nil || !slices.Equal(got, want) {
		t.Fatalf("asked in %q, %v, want %q", got, err, want)
	}

	last := func(after time.Duration, want string) {
		t.Helper()
		if got, err := s.LastTurnStartedBy(ctx, conversation.ID, at.Add(after)); err != nil || got != want {
			t.Errorf("last turn started by %s = %q, %v, want %q", after, got, err, want)
		}
	}
	last(-time.Second, "")
	last(250*time.Millisecond, "whole")
	last(time.Second, "half")
	if _, err := s.RollbackTurns(ctx, conversation.ID, "half", at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	last(time.Second, "whole")
}

// What a session used is read up to a moment, with its price and model.
func TestSwarmUsageBeforeStopsAtTheMoment(t *testing.T) {
	s, ctx := newTestStore(t), context.Background()
	session := seedUsageSession(t, s, domain.HarnessClaudeCode)
	moment := time.Date(2026, 1, 2, 3, 0, 0, 120_000_000, time.UTC)
	source := seedUsageSource(t, s, session, moment)
	cost := int64(7)
	event := func(key, model string, at time.Time) domain.ModelUsageEvent {
		return domain.ModelUsageEvent{
			ProviderID: domain.UsageProviderAnthropic, BillingProviderID: "anthropic", BillingProviderSource: domain.UsageBillingProviderObserved,
			ModelID: model, MeasurementKind: domain.UsageMeasurementNativeReported, Tokens: canonicalUsageTokens(30, 10, 20, 5),
			Costs: domain.UsageEventCosts{EstimatedCostNanos: &cost, PricingVersion: "test"}, CreatedAt: at, SourceEventKey: key,
		}
	}
	apply := func(from, to int64, events ...domain.ModelUsageEvent) {
		t.Helper()
		mustNoError(t, s.ApplyUsageChunk(ctx, source.ID, from, source.UpdatedAt, domain.SourceCursorState{
			ByteOffset: to, State: domain.UsageSourceActive, UpdatedAt: source.UpdatedAt,
		}, events))
	}
	apply(0, 10,
		event("early", "model-a", moment.Add(-time.Hour)),
		event("just before", "model-a", moment.Add(-20*time.Millisecond)),
		event("at", "model-a", moment),
		event("after", "model-b", moment.Add(time.Hour)))
	rows, unplaced, err := s.SwarmUsageBefore(ctx, session.ID, moment)
	mustNoError(t, err)
	if unplaced || len(rows) != 1 || rows[0].ModelID != "model-a" || rows[0].Cost.EventCount != 2 || rows[0].Cost.PricedTotalNanos != 14 ||
		tokenOrNil(rows[0].Tokens.InputTokens) != 60 || tokenOrNil(rows[0].Tokens.CachedInputTokens) != 20 || tokenOrNil(rows[0].Tokens.OutputTokens) != 10 {
		t.Fatalf("usage = %+v (unplaced %v), want the two events before", rows, unplaced)
	}
	apply(10, 20, event("no time", "model-a", time.Time{}))
	rows, unplaced, err = s.SwarmUsageBefore(ctx, session.ID, moment)
	mustNoError(t, err)
	if !unplaced || len(rows) != 1 || rows[0].Cost.EventCount != 2 {
		t.Fatalf("usage = %+v (unplaced %v), want the event with no time named and left out", rows, unplaced)
	}
}

// Goose keeps whole seconds, so what it used in the second of the moment can be
// from either side of it.
func TestSwarmUsageBeforeLeavesOutWhatGooseUsedInTheSecondOfTheMoment(t *testing.T) {
	for name, test := range map[string]struct {
		harness  domain.AgentHarness
		moment   time.Duration
		counted  int64
		unplaced bool
	}{
		"Goose":                       {domain.HarnessGoose, 200 * time.Millisecond, 1, true},
		"Goose, on the second itself": {domain.HarnessGoose, 0, 1, false},
		"an agent with finer times":   {domain.HarnessClaudeCode, 200 * time.Millisecond, 2, false},
	} {
		t.Run(name, func(t *testing.T) {
			s, ctx := newTestStore(t), context.Background()
			session := seedUsageSession(t, s, test.harness)
			second := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
			source := seedUsageSource(t, s, session, second)
			var events []domain.ModelUsageEvent
			for key, at := range map[string]time.Time{"before": second.Add(-time.Second), "in it": second, "after": second.Add(time.Second)} {
				events = append(events, domain.ModelUsageEvent{
					ProviderID: domain.UsageProviderAnthropic, ModelID: "model-a", MeasurementKind: domain.UsageMeasurementNativeReported,
					Tokens: canonicalUsageTokens(30, 10, 20, 5), CreatedAt: at, SourceEventKey: key,
				})
			}
			mustNoError(t, s.ApplyUsageChunk(ctx, source.ID, 0, source.UpdatedAt, domain.SourceCursorState{
				ByteOffset: 10, State: domain.UsageSourceActive, UpdatedAt: source.UpdatedAt,
			}, events))
			rows, unplaced, err := s.SwarmUsageBefore(ctx, session.ID, second.Add(test.moment))
			mustNoError(t, err)
			if len(rows) != 1 || rows[0].Cost.EventCount != test.counted || unplaced != test.unplaced {
				t.Fatalf("usage = %+v (left out %v), want %d counted, left out %v", rows, unplaced, test.counted, test.unplaced)
			}
		})
	}
}

// Messages that waited in the queue go out as one turn, which asks what is asked
// from then on. Where a woken agent's new worker is filed keeps the last one sent.
func TestSwarmOpenRequestsNameTheTurnThatTookTheOthersAlong(t *testing.T) {
	s, ctx, at := newTestStore(t), context.Background(), time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	seedProject(t, s, "shop")
	record := sampleRecord("shop")
	record.Kind, record.Mode = domain.KindOrchestrator, domain.SessionModeChat
	session, err := s.CreateSession(ctx, record)
	must(err)
	conversation, err := s.CreateConversation(ctx, "conv", domain.ConversationScopeSession, "shop", session.ID, at)
	must(err)
	for i, id := range []string{"first", "second"} {
		message := domain.ConversationMessage{ID: "message-" + id, Role: domain.MessageRoleUser, Origin: domain.MessageOriginAutomation, Text: id}
		_, err := s.AppendUserMessage(ctx, conversation.ID, session.ID, "generation", message, id, at.Add(time.Duration(i)*time.Second))
		must(err)
	}
	batch, err := s.ClaimQueuedBatch(ctx, conversation.ID, true, 0, at.Add(2*time.Second))
	must(err)
	if len(batch) != 2 || batch[0].TurnID != "first" {
		t.Fatalf("claimed %+v, want both messages", batch)
	}
	started := at.Add(3 * time.Second)
	must(s.BindTurnToProvider(ctx, "first", "provider-first", started))
	must(s.MarkQueuedBatchStarted(ctx, conversation.ID, []string{"second"}, started))
	must(s.CompleteQueuedBatch(ctx, conversation.ID, []string{"second"}, "provider-first", "", started))
	asked := started.Add(time.Minute)
	must(s.UpsertActivity(ctx, conversation.ID, "", domain.ConversationActivity{
		ID: "ask", ProviderItemID: "ask", RequestID: "ask", Kind: domain.ActivityKindUserInput,
		Status: domain.ActivityStatusPending, Summary: "which?", Detail: []byte(`{}`),
	}, asked))
	open, err := s.SwarmOpenRequests(ctx, conversation.ID)
	must(err)
	if len(open) != 1 || open[0].AskedIn != "first" {
		t.Errorf("open requests = %+v, want one asked in the turn that ran", open)
	}
	filed, err := s.LastTurnStartedBy(ctx, conversation.ID, asked)
	must(err)
	if filed != "second" {
		t.Errorf("a wake is filed under %q, want the last message sent", filed)
	}
}
