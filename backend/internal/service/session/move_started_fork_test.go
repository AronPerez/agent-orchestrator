package session

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

type keptCommander struct {
	*fakeCommander
	kept []bool
}

func (c *keptCommander) RequestKill(ctx context.Context, id domain.SessionID) (sessionmanager.KillResult, error) {
	c.kept = append(c.kept, sessionmanager.KeepsStartedPrograms(ctx))
	return c.fakeCommander.RequestKill(ctx, id)
}

// A session that moves away is not the person archiving it: what its agent
// started on this computer stays.
func TestCompleteMoveLeavesWhatTheAgentStarted(t *testing.T) {
	st := newFakeStore()
	st.sessions["mer-2"] = domain.SessionRecord{ID: "mer-2", ProjectID: "mer", Kind: domain.KindWorker,
		MoveStarted: "move-1", Activity: domain.Activity{State: domain.ActivityExited}}
	commander := &keptCommander{fakeCommander: &fakeCommander{}}
	svc := NewWithDeps(Deps{Manager: commander, Store: moveStore{fakeStore: st}})

	dest := domain.SessionMove{MoveID: "move-1", OrgID: "org-1", SessionID: "cloud-1"}
	if _, err := svc.CompleteMove(context.Background(), "mer-2", MoveCompleteInput{Destination: dest}); err != nil {
		t.Fatal(err)
	}
	if len(commander.kept) != 1 || !commander.kept[0] {
		t.Fatalf("archives that keep what the agent started = %v, want one", commander.kept)
	}
}
