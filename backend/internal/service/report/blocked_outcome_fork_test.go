package report

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// contractReport files one report from a worker with a goal and time limit and
// returns the stored state and the contract outcome.
func contractReport(t *testing.T, mode domain.OrchestratorMode, state domain.ReportState) (domain.ReportState, domain.SessionContractOutcome) {
	t.Helper()
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	deadline := now.Add(time.Hour)
	st := &fakeStore{ok: true, session: domain.SessionRecord{
		ID: "ao-7", ProjectID: "ao", Kind: domain.KindWorker, Goal: "ship it", TimeboxDeadlineAt: &deadline,
	}}
	svc := New(Deps{
		Store: st, Now: func() time.Time { return now },
		Mode:         func(context.Context) domain.OrchestratorMode { return mode },
		Orchestrated: func(context.Context, domain.ProjectID) bool { return true },
	})
	if _, err := svc.Create(context.Background(), CreateInput{SessionID: "ao-7", State: state, Note: "waiting for an answer"}); err != nil {
		t.Fatal(err)
	}
	return st.created.State, st.contractOutcome
}

func TestCreateBlockedReportBlocksContract(t *testing.T) {
	for _, state := range []domain.ReportState{domain.ReportBlocked, domain.ReportNeedsInput, domain.ReportStuck} {
		t.Run(string(state), func(t *testing.T) {
			stored, outcome := contractReport(t, domain.OrchestratorModeV2, state)
			if stored != domain.ReportBlocked || outcome != domain.SessionContractOutcomeBlocked {
				t.Fatalf("stored state = %q, outcome = %q, want blocked and blocked", stored, outcome)
			}
		})
	}
}

func TestCreateContractOutcomesAreUnchangedOnTheWayBackToV1(t *testing.T) {
	for _, tc := range []struct {
		state, stored domain.ReportState
		want          domain.SessionContractOutcome
	}{
		{state: domain.ReportNeedsInput, stored: domain.ReportNeedsInput, want: domain.SessionContractOutcomeBlocked},
		{state: domain.ReportStuck, stored: domain.ReportStuck, want: domain.SessionContractOutcomeBlocked},
		{state: domain.ReportBlocked, stored: domain.ReportNeedsInput, want: domain.SessionContractOutcomeBlocked},
		{state: domain.ReportWaiting, stored: domain.ReportWaiting, want: domain.SessionContractOutcomeNone},
	} {
		t.Run(string(tc.state), func(t *testing.T) {
			stored, outcome := contractReport(t, domain.OrchestratorModeV1, tc.state)
			if stored != tc.stored || outcome != tc.want {
				t.Fatalf("stored state = %q, outcome = %q, want %q and %q", stored, outcome, tc.stored, tc.want)
			}
		})
	}
}
