package session

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// GetLatestReportBySession is the plain fake's answer: no report yet.
func (f *fakeStore) GetLatestReportBySession(context.Context, domain.SessionID) (domain.ReportRecord, bool, error) {
	return domain.ReportRecord{}, false, nil
}

type latestReportStore struct {
	*fakeStore
	latest domain.ReportRecord
}

func (s latestReportStore) GetLatestReportBySession(context.Context, domain.SessionID) (domain.ReportRecord, bool, error) {
	return s.latest, true, nil
}

func TestContractStallOfAWaitingWorkerInV2AndOnTheWayBackToV1(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	deadline := now.Add(time.Hour)
	escalatedAt := now.Add(-30 * time.Minute)
	worker := domain.SessionRecord{
		ID: "contract-stall", ProjectID: "ao", Kind: domain.KindWorker, Goal: "ship it",
		TimeboxDeadlineAt: &deadline, ContractStallEscalatedAt: &escalatedAt,
		Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: now.Add(-45 * time.Minute)},
	}
	waiting := domain.ReportRecord{State: domain.ReportWaiting, CreatedAt: now.Add(-40 * time.Minute)}
	base := newFakeStore()
	base.projects["ao"] = domain.ProjectRecord{ID: "ao", Config: domain.ProjectConfig{WorkerContracts: domain.WorkerContractConfig{StallMinutes: 15}}}

	for _, tc := range []struct {
		name    string
		modes   []domain.OrchestratorMode
		latest  domain.ReportRecord
		agentAt time.Time
		stalled []bool
	}{
		{
			name:    "waiting, V2 switched on and off again",
			modes:   []domain.OrchestratorMode{domain.OrchestratorModeV1, domain.OrchestratorModeV2, domain.OrchestratorModeV1},
			latest:  waiting,
			stalled: []bool{true, false, true},
		},
		{
			name:    "no waiting report",
			modes:   []domain.OrchestratorMode{domain.OrchestratorModeV2},
			latest:  domain.ReportRecord{State: domain.ReportCheckpoint, CreatedAt: waiting.CreatedAt},
			stalled: []bool{true},
		},
		{
			name:    "new direction after the wait",
			modes:   []domain.OrchestratorMode{domain.OrchestratorModeV2},
			latest:  waiting,
			agentAt: now.Add(-35 * time.Minute),
			stalled: []bool{true},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mode domain.OrchestratorMode
			svc := &Service{store: latestReportStore{fakeStore: base, latest: tc.latest}, clock: func() time.Time { return now }}
			svc.SetOrchestratorMode(func(context.Context) domain.OrchestratorMode { return mode })
			rec := worker
			rec.Metadata.LatestInteractionAt = tc.agentAt
			for i, m := range tc.modes {
				mode = m
				sess, err := svc.toSessionWithFacts(context.Background(), rec, []domain.PRFacts{{
					CI: domain.CIFailing, Mergeability: domain.MergeMergeable,
				}}, nil, false, nil, domain.SessionCleanupRecord{}, false)
				if err != nil {
					t.Fatal(err)
				}
				if sess.ContractStalled != tc.stalled[i] {
					t.Fatalf("step %d, mode %s: ContractStalled = %v, want %v", i, m, sess.ContractStalled, tc.stalled[i])
				}
			}
		})
	}
}
