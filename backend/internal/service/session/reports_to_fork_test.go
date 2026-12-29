package session

import (
	"context"
	"fmt"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// sessionReads counts the reads of session rows.
type sessionReads struct {
	*fakeStore
	n int
}

func (s *sessionReads) GetSession(ctx context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	s.n++
	return s.fakeStore.GetSession(ctx, id)
}

func (s *sessionReads) ListSessions(ctx context.Context, id domain.ProjectID) ([]domain.SessionRecord, error) {
	s.n++
	return s.fakeStore.ListSessions(ctx, id)
}

func (s *sessionReads) ListAllSessions(ctx context.Context) ([]domain.SessionRecord, error) {
	s.n++
	return s.fakeStore.ListAllSessions(ctx)
}

func (s *sessionReads) ListLiveSessions(ctx context.Context) ([]domain.SessionRecord, error) {
	s.n++
	return s.fakeStore.ListLiveSessions(ctx)
}

func TestNamingReportReceiversCostsNoReadPerWorker(t *testing.T) {
	open := true
	for name, tc := range map[string]struct {
		filter ListFilter
		want   int
	}{
		// One read of the list, one of the manager in another project, one of the one that is gone.
		"a project":         {ListFilter{ProjectID: "p"}, 3},
		"the open sessions": {ListFilter{Active: &open}, 1},
		"all sessions":      {ListFilter{}, 1},
	} {
		for _, workers := range []int{1, 200} {
			store := newFakeStore()
			for _, rec := range []domain.SessionRecord{
				{ID: "orchestrator", ProjectID: "p", Kind: domain.KindOrchestrator},
				{ID: "closed", ProjectID: "p", Kind: domain.KindWorker, IsTerminated: true},
				{ID: "elsewhere", ProjectID: "q", Kind: domain.KindWorker},
			} {
				store.sessions[rec.ID] = rec
			}
			for i := range workers {
				for _, parent := range []domain.SessionID{"orchestrator", "closed", "elsewhere", "gone", ""} {
					id := domain.SessionID(fmt.Sprintf("%s-worker-%d", parent, i))
					store.sessions[id] = domain.SessionRecord{ID: id, ProjectID: "p", Kind: domain.KindWorker, ParentSessionID: parent}
				}
			}
			reads := &sessionReads{fakeStore: store}
			listed, err := (&Service{store: reads}).List(context.Background(), tc.filter)
			if err != nil {
				t.Fatal(err)
			}
			for _, session := range listed {
				if session.ReportsTo == nil && session.Kind != domain.KindOrchestrator {
					t.Fatalf("%s: %s does not say who gets its reports", name, session.ID)
				}
			}
			if reads.n != tc.want {
				t.Errorf("%s with %d workers of each manager: %d reads of sessions, want %d", name, workers, reads.n, tc.want)
			}
		}
	}
}
