package report

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

func managerStore(edit func(*domain.SessionRecord)) *fakeStore {
	st := &fakeStore{
		session: domain.SessionRecord{ID: "kid", ProjectID: "p", Kind: domain.KindWorker, ParentSessionID: "starter"}, ok: true,
		others: map[domain.SessionID]domain.SessionRecord{
			"starter":      {ID: "starter", ProjectID: "p", Kind: domain.KindWorker},
			"manager":      {ID: "manager", ProjectID: "p", Kind: domain.KindWorker},
			"orchestrator": {ID: "orchestrator", ProjectID: "p", Kind: domain.KindOrchestrator, IsTerminated: true},
		},
	}
	edit(&st.session)
	return st
}

func TestReportsGoToTheManagerNotTheStarter(t *testing.T) {
	for name, tc := range map[string]struct {
		manager, want domain.SessionID
	}{
		"as started": {want: "starter"},
		"a manager":  {manager: "manager", want: "manager"},
		// It was replaced since: the orchestrator's lane has no id, so the new one gets them.
		"a closed orchestrator": {manager: "orchestrator"},
		"a deleted session":     {manager: "gone"},
	} {
		st := managerStore(func(rec *domain.SessionRecord) { rec.ManagerSessionID = tc.manager })
		if _, err := New(Deps{Store: st}).Create(context.Background(), CreateInput{SessionID: "kid", State: domain.ReportStuck, Note: "n"}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if st.created.TargetSessionID != tc.want || st.created.FiledUnder == nil || *st.created.FiledUnder != tc.manager {
			t.Errorf("%s: report = %+v, want target %q", name, st.created, tc.want)
		}
	}
}

// The worker was taught the states of whoever it reported to before.
func TestNoReportIsRefusedBecauseTheManagerChanged(t *testing.T) {
	for _, mode := range []domain.OrchestratorMode{domain.OrchestratorModeV1, domain.OrchestratorModeV2} {
		for _, manager := range []domain.SessionID{"manager", "orchestrator"} {
			for name, input := range map[string]CreateInput{
				"checkpoint":  {State: domain.ReportCheckpoint, Note: "n"},
				"free text":   {Message: "n"},
				"needs input": {State: domain.ReportNeedsInput, Note: "n"},
				"stuck":       {State: domain.ReportStuck, Note: "n"},
				"blocked":     {State: domain.ReportBlocked, Note: "n"},
				"done":        {State: domain.ReportDone, Note: "n"},
				"waiting":     {State: domain.ReportWaiting, Note: "n"},
				"waiting for": {State: domain.ReportWaiting, Note: "n", WaitingFor: time.Hour},
			} {
				st := managerStore(func(rec *domain.SessionRecord) { rec.ManagerSessionID = manager })
				input.SessionID = "kid"
				svc := New(Deps{Store: st, Mode: func(context.Context) domain.OrchestratorMode { return mode },
					Orchestrated: func(context.Context, domain.ProjectID) bool { return true }})
				if _, err := svc.Create(context.Background(), input); err != nil {
					t.Errorf("%s under %s in %s: %v", name, manager, mode, err)
				}
			}
		}
	}
}

type followUpStore struct {
	*fakeStore
	followUp domain.OrchestratorFollowUp
}

func (s followUpStore) GetOrchestratorFollowUp(_ context.Context, id string) (domain.OrchestratorFollowUp, bool, error) {
	return s.followUp, id == s.followUp.ID, nil
}

func TestAnAnswerToTheOrchestratorStillGoesToItUnderAnotherManager(t *testing.T) {
	ask := domain.OrchestratorFollowUp{ID: "f", ProjectID: "p", TargetSessionID: "kid", Status: domain.FollowUpOpen}
	for _, manager := range []domain.SessionID{"starter", "manager"} {
		st := followUpStore{fakeStore: managerStore(func(rec *domain.SessionRecord) { rec.ManagerSessionID = manager }), followUp: ask}
		svc := New(Deps{Store: st, Mode: func(context.Context) domain.OrchestratorMode { return domain.OrchestratorModeV2 },
			Orchestrated: func(context.Context, domain.ProjectID) bool { return true }})
		for _, state := range []domain.ReportState{domain.ReportDone, domain.ReportBlocked} {
			if _, err := svc.Create(context.Background(), CreateInput{SessionID: "kid", State: state, Note: "n", FollowUpID: "f"}); err != nil {
				t.Fatalf("manager %q, %s: %v", manager, state, err)
			}
			if st.created.TargetSessionID != "" || st.created.FollowUpID != "f" || st.created.State != state {
				t.Errorf("manager %q: report = %+v", manager, st.created)
			}
		}
		_, err := svc.Create(context.Background(), CreateInput{SessionID: "kid", State: domain.ReportDone, Note: "n", FollowUpID: "other"})
		var refused *apierr.Error
		if !errors.As(err, &refused) {
			t.Errorf("manager %q: an unknown follow-up gave %v", manager, err)
		}
	}
}

func TestABatchWaitsForTheManagersOwnWorkersOnly(t *testing.T) {
	start := time.Date(2026, 10, 12, 9, 0, 0, 0, time.UTC)
	for name, tc := range map[string]struct {
		working domain.SessionRecord
		waits   bool
	}{
		"given to the manager":     {domain.SessionRecord{ManagerSessionID: "m"}, true},
		"started by it":            {domain.SessionRecord{ParentSessionID: "m"}, true},
		"started by it, then gone": {domain.SessionRecord{ParentSessionID: "m", ManagerSessionID: "orch"}, false},
		"of nobody":                {domain.SessionRecord{}, false},
	} {
		h := newEarlyFlushHarness(start)
		working := earlyWorker("b", domain.ActivityActive, start)
		working.ManagerSessionID, working.ParentSessionID = tc.working.ManagerSessionID, tc.working.ParentSessionID
		reporter := earlyWorker("a", domain.ActivityIdle, start.Add(-time.Minute))
		reporter.ManagerSessionID = "m"
		h.store.setSessions(earlyOrchestrator(), earlyWorker("m", domain.ActivityIdle, start.Add(-time.Minute)), reporter, working)
		done := doneAt("done-a", "a", start, "finished")
		done.TargetSessionID = "m"
		h.store.add(done)
		h.now = start.Add(domain.ReportEarlyFlushDebounce)
		h.run(t)
		if sent := len(h.delivery.submitted()); (sent == 0) != tc.waits {
			t.Errorf("%s: %d messages sent, waits = %v", name, sent, tc.waits)
		}
	}
}
