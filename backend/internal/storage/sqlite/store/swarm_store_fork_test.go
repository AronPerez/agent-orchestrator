package store_test

import (
	"context"
	"errors"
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
	if err := s.SaveSwarm(ctx, moved, moved.State, nil, 0); err != nil {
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
			return s.SaveSwarm(ctx, domain.Swarm{ID: "one"}, domain.SwarmOpen, nil, 0)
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
