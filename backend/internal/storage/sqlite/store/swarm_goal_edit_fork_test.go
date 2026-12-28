package store_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// queuedGoal is a goal waiting in a chat's queue, with the record it wrote.
func queuedGoal(t *testing.T) (*sqlite.Store, domain.SessionID, string) {
	t.Helper()
	s, session, conversation := conversationFixture(t)
	queueMessage(t, s, session, conversation, "goal-1", domain.GoalMessageIDPrefix+"one", "ship the first draft")
	return s, session, conversation
}

func queueMessage(t *testing.T, s *sqlite.Store, session domain.SessionID, conversation, turn, clientMessageID, text string) {
	t.Helper()
	created, err := s.AppendUserMessage(context.Background(), conversation, session, "gen-1", domain.ConversationMessage{
		ID: turn + "-message", ClientMessageID: clientMessageID, Text: text, Origin: domain.MessageOriginHuman,
	}, turn, histClock)
	if err != nil || !created {
		t.Fatalf("append %s: created=%v err=%v", turn, created, err)
	}
}

func editQueued(s *sqlite.Store, conversation, turn, text string, revision int64, delivery domain.ConversationQueuedEditDelivery) error {
	return s.UpdateQueuedTurnMessage(context.Background(), conversation, turn, text, "", revision, histClock.Add(time.Minute), delivery)
}

func onlySwarm(t *testing.T, s *sqlite.Store) domain.Swarm {
	t.Helper()
	swarms, err := s.ListSwarms(context.Background(), domain.SwarmFilter{ProjectID: "hist"})
	if err != nil || len(swarms) != 1 {
		t.Fatalf("swarms = %+v, %v", swarms, err)
	}
	return swarms[0]
}

func TestEditingAQueuedGoalChangesItsSwarm(t *testing.T) {
	s, session, conversation := queuedGoal(t)
	record := onlySwarm(t, s)
	record.Workers = []domain.SwarmWorker{{SessionID: "hist-9", Name: "builder", State: domain.SwarmWorkerWorking}}
	if _, err := s.SaveSwarm(context.Background(), record, record.State, []domain.SessionID{session}, 0); err != nil {
		t.Fatalf("save the workers: %v", err)
	}

	if err := editQueued(s, conversation, "goal-1", "ship the second draft", 0, domain.ConversationQueuedEditDelivery{}); err != nil {
		t.Fatalf("edit: %v", err)
	}

	got := onlySwarm(t, s)
	if got.Goal != "ship the second draft" {
		t.Fatalf("goal = %q", got.Goal)
	}
	if len(got.Workers) != 1 || got.Workers[0].Name != "builder" || got.State != domain.SwarmOpen {
		t.Fatalf("the rest of the record changed: %+v", got)
	}
}

func TestEditingAnotherQueuedMessageLeavesTheSwarmsGoal(t *testing.T) {
	s, session, conversation := queuedGoal(t)
	queueMessage(t, s, session, conversation, "plain-1", "plain", "and then this")

	if err := editQueued(s, conversation, "plain-1", "and then that", 0, domain.ConversationQueuedEditDelivery{}); err != nil {
		t.Fatalf("edit: %v", err)
	}

	if got := onlySwarm(t, s).Goal; got != "ship the first draft" {
		t.Fatalf("goal = %q", got)
	}
}

// A delivery that is sent again must not put its text back over a later one.
func TestARepeatedGoalEditChangesTheSwarmOnce(t *testing.T) {
	s, _, conversation := queuedGoal(t)
	first := domain.ConversationQueuedEditDelivery{ClientMessageID: "edit-1", RequestHash: "hash-1"}
	if err := editQueued(s, conversation, "goal-1", "ship the second draft", 0, first); err != nil {
		t.Fatalf("edit: %v", err)
	}
	if err := editQueued(s, conversation, "goal-1", "ship the third draft", 1, domain.ConversationQueuedEditDelivery{ClientMessageID: "edit-2", RequestHash: "hash-2"}); err != nil {
		t.Fatalf("second edit: %v", err)
	}

	if err := editQueued(s, conversation, "goal-1", "ship the second draft", 0, first); err != nil {
		t.Fatalf("repeat: %v", err)
	}

	if got := onlySwarm(t, s).Goal; got != "ship the third draft" {
		t.Fatalf("goal = %q", got)
	}
}

func TestAGoalThatIsNoLongerQueuedKeepsItsText(t *testing.T) {
	for name, leave := range map[string]func(s *sqlite.Store, conversation string) error{
		"started": func(s *sqlite.Store, _ string) error {
			return s.MarkTurnDispatching(context.Background(), "goal-1")
		},
		"cancelled": func(s *sqlite.Store, conversation string) error {
			return s.CancelQueuedTurnByID(context.Background(), conversation, "goal-1", histClock.Add(time.Second))
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, conversation := queuedGoal(t)
			if err := leave(s, conversation); err != nil {
				t.Fatalf("leave the queue: %v", err)
			}

			err := editQueued(s, conversation, "goal-1", "too late", 0, domain.ConversationQueuedEditDelivery{})

			if !errors.Is(err, store.ErrQueuedTurnNotAvailable) {
				t.Fatalf("edit error = %v, want ErrQueuedTurnNotAvailable", err)
			}
			if got := onlySwarm(t, s).Goal; got != "ship the first draft" {
				t.Fatalf("goal = %q", got)
			}
		})
	}
}

const hiddenBlock = "\n\n<ao-worker-reports>\nReports since your previous turn: tests pass\n</ao-worker-reports>"

// A client may send back the stored text, with the block the chat hides.
func TestEditingAQueuedGoalKeepsTheHiddenBlockOffItsSwarm(t *testing.T) {
	s, _, conversation := queuedGoal(t)

	if err := editQueued(s, conversation, "goal-1", "ship the second draft"+hiddenBlock, 0, domain.ConversationQueuedEditDelivery{}); err != nil {
		t.Fatalf("edit: %v", err)
	}

	if got := onlySwarm(t, s).Goal; got != "ship the second draft" {
		t.Fatalf("goal = %q", got)
	}
}

// Records written before goals were saved as typed still hold the block.
func TestASwarmSavedWithTheHiddenBlockReadsAsTyped(t *testing.T) {
	s, session, conversation, dbPath := guardedConversationFixture(t)
	queueMessage(t, s, session, conversation, "goal-1", domain.GoalMessageIDPrefix+"one", "ship the first draft")
	raw, err := sql.Open("sqlite", "file:"+dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	if _, err := raw.Exec("UPDATE swarm_requests SET goal = ?", "ship the first draft"+hiddenBlock); err != nil {
		t.Fatalf("write an old record: %v", err)
	}

	if got := onlySwarm(t, s).Goal; got != "ship the first draft" {
		t.Fatalf("goal = %q", got)
	}
}
