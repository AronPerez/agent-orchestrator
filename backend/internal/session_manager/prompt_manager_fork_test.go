package sessionmanager

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestAWorkerIsToldItsPresentManager(t *testing.T) {
	const own = "The user started this task themselves"
	mode := domain.OrchestratorModeV2
	mgr, store, _ := newChatManager(t, &recordingLauncher{})
	seedV2Orchestrator(store, domain.ActivityIdle)
	mgr.SetOrchestratorMode(modeSetting(&mode))
	for _, id := range []domain.SessionID{"mer-2", "mer-4"} {
		store.sessions[id] = domain.SessionRecord{ID: id, ProjectID: chatTestProject, Kind: domain.KindWorker}
	}
	closed := domain.SessionRecord{ID: "mer-5", ProjectID: chatTestProject, Kind: domain.KindWorker, IsTerminated: true}
	store.sessions[closed.ID] = closed
	for name, tc := range map[string]struct {
		worker        domain.SessionRecord
		v1            bool
		want, without []string
	}{
		"given another manager": {
			worker: domain.SessionRecord{ParentSessionID: "mer-2", ManagerSessionID: "mer-4"},
			want: []string{"Report meaningful progress to your manager (`mer-4`):", "`ao send --session mer-4 ",
				"You report to another session, your manager. Send your requests to it, not to your orchestrator,",
				"ask your manager (the orchestrator if that session has ended)."},
			without: []string{"mer-2", "started you", own},
		},
		"given another manager, V1": {
			worker: domain.SessionRecord{ParentSessionID: "mer-2", ManagerSessionID: "mer-4"}, v1: true,
			want: []string{"Report meaningful progress to your manager (`mer-4`):"}, without: []string{"mer-2", "started you"},
		},
		"given to the orchestrator": {
			worker: domain.SessionRecord{ParentSessionID: "mer-2", ManagerSessionID: "mer-orchestrator"},
			want:   []string{"`ao send --session mer-orchestrator ", "ao report --blocked"}, without: []string{"mer-2", "started you"},
		},
		"its manager closed": {
			worker: domain.SessionRecord{ParentSessionID: "mer-2", ManagerSessionID: "mer-5"},
			want:   []string{"`ao send --session mer-orchestrator "}, without: []string{"mer-2", "mer-5"},
		},
		"started by the user": {
			worker:  domain.SessionRecord{StartedByUser: true, ManagerSessionID: "mer-4"},
			want:    []string{"Report meaningful progress to your manager (`mer-4`):", own},
			without: []string{"the orchestrator gets it with its next turn", "bring blockers and decisions to them"},
		},
		"started by the user, given to the orchestrator": {
			worker: domain.SessionRecord{StartedByUser: true, ManagerSessionID: "mer-orchestrator"},
			want:   []string{own, "It wakes the orchestrator."}, without: []string{"it is not woken by it"},
		},
		"as started": {
			worker: domain.SessionRecord{ParentSessionID: "mer-2"},
			want:   []string{"Report meaningful progress to the session that started you (`mer-2`):"}, without: []string{"your manager"},
		},
	} {
		mode = domain.OrchestratorModeV2
		if tc.v1 {
			mode = domain.OrchestratorModeV1
		}
		tc.worker.ID, tc.worker.ProjectID, tc.worker.Kind = "mer-3", chatTestProject, domain.KindWorker
		store.sessions["mer-3"] = tc.worker
		got, err := mgr.buildSystemPrompt(context.Background(), domain.KindWorker, chatTestProject, "mer-3", "", true)
		if err != nil {
			t.Fatal(err)
		}
		wantText(t, name, got, tc.want, tc.without)
	}
}
