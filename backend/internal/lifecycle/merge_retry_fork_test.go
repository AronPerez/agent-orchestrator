package lifecycle

import (
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// A refused archive leaves the worker exited, and the next pass tries again.
func TestArchiveMergedWorkersTriesAgainAfterARefusedArchive(t *testing.T) {
	m, st, _ := newManager()
	terminator := &fakeCompletionTerminator{err: errors.New("the agent could not be stopped")}
	m.SetCompletionTerminator(terminator)
	rec := exited("mer-1")
	rec.Kind, rec.TerminateOnPRMerge = domain.KindWorker, true
	st.sessions[rec.ID] = rec
	st.prs[rec.ID] = []domain.PullRequest{{URL: "pr1", Merged: true}}

	m.ArchiveMergedWorkers(ctx, []domain.SessionRecord{rec})
	terminator.err = nil
	m.ArchiveMergedWorkers(ctx, []domain.SessionRecord{rec})

	if terminator.calls != 2 {
		t.Fatalf("archive tries = %d, want 2", terminator.calls)
	}
}
