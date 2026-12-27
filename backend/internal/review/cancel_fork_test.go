package review

import (
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// Cancelling interrupts a reviewer in a terminal and never stops it, also when
// its review began before a restart.
func TestCancelNeverStopsAReviewerInATerminal(t *testing.T) {
	for name, handle := range map[string]string{"with a terminal": "review-mer-1", "without one": ""} {
		t.Run(name, func(t *testing.T) {
			store := &fakeStore{
				review: &domain.Review{ID: "rev-1", SessionID: "mer-1", Harness: domain.ReviewerCodex, InterfaceMode: domain.ReviewerInterfaceTUI, ReviewerHandleID: handle},
				runs: []domain.ReviewRun{{
					ID: "run-1", ReviewID: "rev-1", SessionID: "mer-1", Harness: domain.ReviewerCodex,
					PRURL: "https://github.com/o/r/pull/1", TargetSHA: "sha1", Status: domain.ReviewRunRunning,
				}},
			}
			launcher := &fakeLauncher{}
			eng := newEngineForTest(store, fakeSessions{rec: liveWorker(), ok: true}, prAt("sha1"), fakeProjects{}, launcher)
			if !eng.fromPreviousDaemon(store.runs[0]) {
				t.Fatal("the review began after the restart")
			}
			if _, err := eng.Cancel(t.Context(), "mer-1"); err != nil {
				t.Fatal(err)
			}
			if launcher.destroyCalls != 0 || launcher.cancelled != (handle != "") {
				t.Fatalf("stopped %d times, interrupted = %v", launcher.destroyCalls, launcher.cancelled)
			}
			if got := store.runs[0].Status; got != domain.ReviewRunCancelled {
				t.Fatalf("the review run is %s, want cancelled", got)
			}
		})
	}
}
