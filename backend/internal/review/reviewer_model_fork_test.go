package review

import (
	"errors"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A Chat can have changed its model since its launch. A model named while it reviews
// another PR is compared with the one it is on by now.
func TestNamedModelIsComparedWithTheChatsOwn(t *testing.T) {
	for named, handedOver := range map[string]bool{"model-a": false, "model-b": true} {
		t.Run(named, func(t *testing.T) {
			store := &fakeStore{
				review: &domain.Review{ID: "rev-1", SessionID: "mer-1", Harness: domain.ReviewerCodex, InterfaceMode: domain.ReviewerInterfaceChat,
					ReviewerHandleID: "review-chat:rev-1", AgentSessionID: "native-1", ProviderConversationID: "native-1", ReviewerLaunchID: "launch-1"},
				runs: []domain.ReviewRun{
					{ID: "run-1", ReviewID: "rev-1", SessionID: "mer-1", PRURL: "https://github.com/o/r/pull/2", TargetSHA: "sha0", Harness: domain.ReviewerCodex,
						LaunchID: "launch-1", ReviewerModel: "model-a", Status: domain.ReviewRunCompleted, Verdict: domain.VerdictApproved},
					{ID: "run-2", ReviewID: "rev-1", SessionID: "mer-1", PRURL: "https://github.com/o/r/pull/2", TargetSHA: "sha1", Harness: domain.ReviewerCodex,
						LaunchID: "launch-1", ReviewerModel: "model-b", Status: domain.ReviewRunRunning},
				},
				settledChats: map[string]bool{"rev-1": false},
				chatSettings: domain.ConversationSettings{Model: "model-b"},
			}
			worker := liveWorker()
			worker.ReviewerHarness = domain.ReviewerCodex
			launcher := &fakeLauncher{alive: true, interfaceMode: domain.ReviewerInterfaceChat, handle: "review-chat:rev-1"}
			prs := fakePRs{prs: []domain.PullRequest{
				{URL: "https://github.com/o/r/pull/1", Number: 1, HeadSHA: "sha1"},
				{URL: "https://github.com/o/r/pull/2", Number: 2, HeadSHA: "sha1"},
			}}
			eng := newEngineForTest(store, fakeSessions{rec: worker, ok: true}, prs, fakeProjects{}, launcher)

			result, err := eng.TriggerWithOptions(t.Context(), "mer-1", TriggerOptions{Config: domain.AgentConfig{Model: named}, PRURL: "https://github.com/o/r/pull/1"})
			if !handedOver {
				if !errors.Is(err, ErrReviewAlreadyRunning) || !strings.Contains(err.Error(), "model-b") {
					t.Fatalf("got %v, want to hear that the reviewer works on model-b", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !launcher.notified || launcher.spawned || result.Run.ReviewerModel != "model-b" {
				t.Fatalf("notified %v, spawned %v, recorded %q; want the running reviewer on model-b", launcher.notified, launcher.spawned, result.Run.ReviewerModel)
			}
		})
	}
}
