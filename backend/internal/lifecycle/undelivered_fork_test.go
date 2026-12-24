package lifecycle

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A queued note that was judged stale would be dropped without anyone hearing.
func TestQueuedNudgeStaleKeepsNotesAboutUndeliveredMessages(t *testing.T) {
	m, st, _ := newManager()
	st.prs["w-1"] = []domain.PullRequest{{URL: donePR, SessionID: "w-1", Merged: true}}
	note := domain.UndeliveredNoticePrefix + "turn-1"
	for _, id := range []string{note, note + ":1"} {
		stale, _, err := m.QueuedNudgeStale(context.Background(), "w-1", id)
		if err != nil || stale {
			t.Fatalf("QueuedNudgeStale(%q) = %v, %v; want the note delivered", id, stale, err)
		}
	}
}
