package review

import (
	"errors"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A Chat can have changed its model since its launch. A model or effort named while it
// reviews is compared with what it is on by now, here model-b with high effort. No
// model is saved.
func TestNamedModelIsComparedWithTheChatsOwn(t *testing.T) {
	const otherPR, runningPR = "https://github.com/o/r/pull/1", "https://github.com/o/r/pull/2"
	effort := func(level string) domain.AgentConfig { return domain.AgentConfig{Effort: level} }
	for name, tc := range map[string]struct {
		named    domain.AgentConfig
		terminal bool   // It keeps what it was launched with: model-a.
		pr       string // otherPR when empty
		refused  string // the model the refusal names
		fresh    bool   // Another reviewer takes over.
		recorded domain.AgentConfig
	}{
		"another model":              {named: domain.AgentConfig{Model: "model-a"}, refused: "model-b"},
		"its model":                  {named: domain.AgentConfig{Model: "model-b"}, recorded: domain.AgentConfig{Model: "model-b", Effort: "high"}},
		"another effort":             {named: effort("low"), refused: "model-b"},
		"its effort":                 {named: effort("high"), recorded: domain.AgentConfig{Model: "model-b", Effort: "high"}},
		"its effort, in a terminal":  {named: effort("high"), terminal: true, refused: "model-a"},
		"another effort for its own": {named: effort("low"), pr: runningPR, fresh: true, recorded: effort("low")},
	} {
		t.Run(name, func(t *testing.T) {
			store := &fakeStore{
				review: &domain.Review{ID: "rev-1", SessionID: "mer-1", Harness: domain.ReviewerCodex, InterfaceMode: domain.ReviewerInterfaceChat,
					ReviewerHandleID: "review-chat:rev-1", AgentSessionID: "native-1", ProviderConversationID: "native-1", ReviewerLaunchID: "launch-1"},
				runs: []domain.ReviewRun{
					{ID: "run-1", ReviewID: "rev-1", SessionID: "mer-1", PRURL: runningPR, TargetSHA: "sha0", Harness: domain.ReviewerCodex,
						LaunchID: "launch-1", ReviewerModel: "model-a", ReviewerEffort: "high", Status: domain.ReviewRunCompleted, Verdict: domain.VerdictApproved},
					{ID: "run-2", ReviewID: "rev-1", SessionID: "mer-1", PRURL: runningPR, TargetSHA: "sha1", Harness: domain.ReviewerCodex,
						LaunchID: "launch-1", ReviewerModel: "model-b", ReviewerEffort: "high", Status: domain.ReviewRunRunning},
				},
				settledChats: map[string]bool{"rev-1": false},
				chatSettings: domain.ConversationSettings{Model: "model-b", ReasoningEffort: "high"},
			}
			worker := liveWorker()
			worker.ReviewerHarness = domain.ReviewerCodex
			launcher := &fakeLauncher{alive: true, interfaceMode: domain.ReviewerInterfaceChat, handle: "review-chat:rev-1"}
			if tc.terminal {
				store.review.InterfaceMode, store.review.ReviewerHandleID, store.review.ProviderConversationID = domain.ReviewerInterfaceTUI, "pane", ""
				launcher.interfaceMode, launcher.handle = domain.ReviewerInterfaceTUI, "pane"
			}
			if tc.pr == "" {
				tc.pr = otherPR
			}
			prs := fakePRs{prs: []domain.PullRequest{
				{URL: otherPR, Number: 1, HeadSHA: "sha1"},
				{URL: runningPR, Number: 2, HeadSHA: "sha2"}, // It has a new commit since its review began.
			}}
			eng := newEngineForTest(store, fakeSessions{rec: worker, ok: true}, prs, fakeProjects{}, launcher)

			result, err := eng.TriggerWithOptions(t.Context(), "mer-1", TriggerOptions{Config: tc.named, PRURL: tc.pr})
			if tc.refused != "" {
				if !errors.Is(err, ErrReviewAlreadyRunning) || !strings.Contains(err.Error(), tc.refused) {
					t.Fatalf("got %v, want to hear that the reviewer works on %s", err, tc.refused)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			recorded := domain.AgentConfig{Model: result.Run.ReviewerModel, Effort: result.Run.ReviewerEffort}
			if launcher.notified == tc.fresh || launcher.spawned != tc.fresh || recorded != tc.recorded {
				t.Fatalf("notified %v, spawned %v, recorded %+v; want a fresh reviewer %v and %+v", launcher.notified, launcher.spawned, recorded, tc.fresh, tc.recorded)
			}
			if tc.fresh && launcher.gotSpec.AgentConfig != tc.recorded {
				t.Fatalf("the fresh reviewer starts on %+v, want %+v", launcher.gotSpec.AgentConfig, tc.recorded)
			}
		})
	}
}
