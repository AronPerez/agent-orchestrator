package sessionmanager

import (
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A V2 orchestrator's worker is told to start workers only when its project allows it.
func TestWorkerPromptFollowsTheProjectsWorkerStartsSetting(t *testing.T) {
	const (
		onlyOrchestrator = "Only the orchestrator starts other workers"
		askOrchestrator  = "ask the orchestrator to spawn additional worker sessions"
		whereYouWork     = "starting one elsewhere is refused"
	)
	prompt := func(v2, allowed, chat bool, parentID string) string {
		return buildSystemPromptText(systemPromptConfig{Role: sessionPromptRoleWorker, OrchestratorSessionID: "ao-1", ParentSessionID: parentID, V2: v2, Chat: chat,
			Project: promptProject{ID: "ao", Repo: "o/r", WorkersMayStartWorkers: allowed}})
	}
	for _, chat := range []bool{true, false} {
		start := "start a session with `ao spawn`"
		if chat {
			start = "start a session with `session_spawn`"
		}
		// Started by the orchestrator, or by another worker.
		for _, parent := range []string{"", "ao-1", "ao-7"} {
			off := prompt(true, false, chat, parent)
			if !strings.Contains(off, onlyOrchestrator) || strings.Contains(off, start) || strings.Contains(off, whereYouWork) {
				t.Errorf("chat=%v parent=%q: with the setting off the worker is not told that only the orchestrator starts workers", chat, parent)
			}
			on := prompt(true, true, chat, parent)
			if strings.Contains(on, onlyOrchestrator) || strings.Contains(on, askOrchestrator) || !strings.Contains(on, start) || !strings.Contains(on, whereYouWork) {
				t.Errorf("chat=%v parent=%q: with the setting on the worker is not told it may start workers", chat, parent)
			}
		}
		if prompt(false, true, chat, "") != prompt(false, false, chat, "") {
			t.Errorf("chat=%v: the setting changed a V1 worker's instructions", chat)
		}
	}
}

func TestPromptProjectCarriesTheWorkerStartsSetting(t *testing.T) {
	project := promptProjectContext("mer", domain.ProjectRecord{ID: "mer", Config: domain.ProjectConfig{WorkersMayStartWorkers: true}})
	if !project.WorkersMayStartWorkers {
		t.Error("the prompt lost the project's setting")
	}
}
