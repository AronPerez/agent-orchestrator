package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/push"
	projectsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/project"
)

type pushIdentityFake struct {
	view projectsvc.IdentityView
	ok   bool
	err  error
}

func (f pushIdentityFake) Identity(context.Context, domain.ProjectID) (projectsvc.IdentityView, bool, error) {
	return f.view, f.ok, f.err
}

func TestPushOrchestratorsShowOnlyAnOrchestratorThatChats(t *testing.T) {
	juno := projectsvc.IdentityView{OrchestratorID: "6f1c", Name: "Juno", Color: "violet.listener"}
	noChat := juno
	noChat.ChatUnsupported = true
	for name, tc := range map[string]struct {
		fake pushIdentityFake
		want push.Orchestrator
		ok   bool
	}{
		"orchestrator":            {pushIdentityFake{view: juno, ok: true}, push.Orchestrator{ID: "6f1c", Name: "Juno", Look: "violet.listener"}, true},
		"agent cannot chat":       {pushIdentityFake{view: noChat, ok: true}, push.Orchestrator{}, false},
		"unknown project":         {pushIdentityFake{}, push.Orchestrator{}, false},
		"projects cannot be read": {pushIdentityFake{view: juno, ok: true, err: errors.New("db closed")}, push.Orchestrator{}, false},
	} {
		got, ok := pushOrchestrators{identities: tc.fake}.OrchestratorIdentity(t.Context(), "release-app")
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: got %+v %v, want %+v %v", name, got, ok, tc.want, tc.ok)
		}
	}
}

type pushSessionsFake struct {
	pushOrchestratorSessions
	sessions []domain.SessionRecord
	err      error
}

func (f pushSessionsFake) ListSessions(context.Context, domain.ProjectID) ([]domain.SessionRecord, error) {
	return f.sessions, f.err
}

func TestPushOrchestratorsNameTheNewestOpenOne(t *testing.T) {
	src := pushOrchestrators{sessions: pushSessionsFake{sessions: []domain.SessionRecord{
		{ID: "old", Kind: domain.KindOrchestrator, CreatedAt: time.Unix(1, 0)},
		{ID: "new", Kind: domain.KindOrchestrator, CreatedAt: time.Unix(2, 0)},
		{ID: "closed", Kind: domain.KindOrchestrator, CreatedAt: time.Unix(3, 0), IsTerminated: true},
	}}}
	if got, ok, err := src.ActiveOrchestrator(t.Context(), "release-app"); err != nil || !ok || got.ID != "new" {
		t.Errorf("active = %q %v %v, want new", got.ID, ok, err)
	}
	src.sessions = pushSessionsFake{err: errors.New("db closed")}
	if _, ok, err := src.ActiveOrchestrator(t.Context(), "release-app"); err == nil || ok {
		t.Errorf("unread sessions: ok = %v, err = %v", ok, err)
	}
}
