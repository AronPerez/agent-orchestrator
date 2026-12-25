package sessionmanager

import (
	"context"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// Where a worker is told to bring its requests. The V1 text is written out, so a change to it fails.
const (
	orchestratorRequests = "## Orchestrator Agent Coordination\n\nAn active orchestrator session exists for this project.\n\n" +
		"Message it only for true blockers, cross-session coordination, or decisions you cannot resolve locally:\n\n" +
		"`ao send --session mer-orchestrator --message \"<your message>\"`"
	orchestratorHelp   = "If CI or review follow-up needs parallel help, ask the orchestrator to spawn additional worker sessions."
	orchestratorReview = "before running `ao review trigger`, ask the user or the orchestrator whether to start"
	starterHelp        = "If CI or review follow-up needs parallel help, ask the session that started you (the orchestrator if that session has ended)."
	starterReview      = "before running `ao review trigger`, ask the user or the session that started you (the orchestrator if that session has ended) whether to start"
)

func builderConfig(v2, allowed bool, parentID string) systemPromptConfig {
	return systemPromptConfig{
		Role: sessionPromptRoleWorker, OrchestratorSessionID: "mer-orchestrator", ParentSessionID: parentID, V2: v2,
		Project: promptProject{ID: "mer", Name: "Mercury", Repo: "o/r", WorkersMayStartWorkers: allowed},
	}
}

func wantText(t *testing.T, name, got string, want, without []string) {
	t.Helper()
	for _, text := range want {
		if !strings.Contains(got, text) {
			t.Errorf("%s: missing %q in:\n%s", name, text, got)
		}
	}
	for _, text := range without {
		if strings.Contains(got, text) {
			t.Errorf("%s: says %q in:\n%s", name, text, got)
		}
	}
}

func TestV2BuilderBringsItsRequestsToTheSessionThatStartedIt(t *testing.T) {
	got := buildSystemPromptText(builderConfig(true, false, "mer-2"))
	wantText(t, "builder", got, []string{
		"Another session started you. Send your requests to that session, not to your orchestrator,",
		"`ao send --session mer-2 --message \"<your message>\"`",
		"Only when that session has ended, send them to your orchestrator with `ao send --session mer-orchestrator --message \"<your message>\"`.",
		"Report meaningful progress to the session that started you (`mer-2`):",
		starterHelp, starterReview,
	}, []string{
		"Your orchestrator has an active session.", "ask the orchestrator to spawn additional", "the user or the orchestrator",
	})
}

func TestV2BuilderThatMayStartWorkersKeepsItsOwnParallelHelpLine(t *testing.T) {
	got := buildSystemPromptText(builderConfig(true, true, "mer-2"))
	wantText(t, "builder", got, []string{
		"If CI or review follow-up needs parallel help, start another worker session where you work.",
		"`ao send --session mer-2 --message \"<your message>\"`",
	}, []string{starterHelp})
}

func TestV2BuilderWithNoOrchestratorIsNotSentToOne(t *testing.T) {
	cfg := builderConfig(true, false, "mer-2")
	cfg.OrchestratorSessionID = ""
	wantText(t, "builder", buildSystemPromptText(cfg), []string{
		"needs parallel help, ask the session that started you.",
		"ask the user or the session that started you whether to start",
	}, []string{"orchestrator if that session has ended"})
}

// Managers, and workers whose manager is gone, keep bringing their requests to the orchestrator.
func TestV2WorkerWithoutALiveManagerBringsItsRequestsToTheOrchestrator(t *testing.T) {
	ended := builderConfig(true, false, "")
	ended.HasParent = true
	for name, cfg := range map[string]systemPromptConfig{
		"started by nobody":            builderConfig(true, false, ""),
		"started by the orchestrator":  builderConfig(true, false, "mer-orchestrator"),
		"the starting session is gone": ended,
	} {
		wantText(t, name, buildSystemPromptText(cfg), []string{
			"`ao send --session mer-orchestrator --message \"<your message>\"`", orchestratorHelp, orchestratorReview,
		}, []string{"Another session started you", starterHelp, starterReview})
	}
	own := builderConfig(true, false, "")
	own.StartedByUser = true
	wantText(t, "started by the user", buildSystemPromptText(own), []string{
		"bring blockers and decisions to them. Message the orchestrator only when the user asks you to",
		orchestratorReview,
	}, []string{"Another session started you"})
}

func TestV1BuilderInstructionsAreUnchanged(t *testing.T) {
	for _, parentID := range []string{"", "mer-2"} {
		wantText(t, "v1 parent="+parentID, buildSystemPromptText(builderConfig(false, false, parentID)), []string{
			orchestratorRequests, trackedTaskText, orchestratorHelp, orchestratorReview,
		}, []string{"session that started you whether", starterHelp, "Another session started you"})
	}
}

func TestABuilderGetsV1InstructionsBackWhenV2IsSwitchedOff(t *testing.T) {
	mode := domain.OrchestratorModeV2
	mgr, store, _ := newChatManager(t, &recordingLauncher{})
	seedV2Orchestrator(store, domain.ActivityIdle)
	mgr.SetOrchestratorMode(modeSetting(&mode))
	manager := domain.SessionRecord{ID: "mer-2", ProjectID: chatTestProject, Kind: domain.KindWorker}
	store.sessions[manager.ID] = manager
	store.sessions["mer-3"] = domain.SessionRecord{ID: "mer-3", ProjectID: chatTestProject, Kind: domain.KindWorker, ParentSessionID: manager.ID}
	prompt := func() string {
		got, err := mgr.buildSystemPrompt(context.Background(), domain.KindWorker, chatTestProject, "mer-3", "", true)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}

	wantText(t, "v2", prompt(), []string{"`ao send --session mer-2 "}, nil)

	manager.IsTerminated = true
	store.sessions[manager.ID] = manager
	wantText(t, "v2, manager ended", prompt(), []string{"`ao send --session mer-orchestrator "}, []string{"ao send --session mer-2 "})

	manager.IsTerminated = false
	store.sessions[manager.ID] = manager
	mode = domain.OrchestratorModeV1
	wantText(t, "v2 switched off", prompt(), []string{
		"`ao send --session mer-orchestrator --message \"<your message>\"`",
		"Report meaningful progress to the session that started you (`mer-2`):",
	}, []string{"ao send --session mer-2 ", "Another session started you"})
}
