package report

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A parent on another host is only an id here: a local session that happens to
// share it must not receive the child's reports. Contract notices go to the same
// recipient as the child's own reports.
func TestReportTargetFollowsTheLocalParentOnly(t *testing.T) {
	lookalike := map[domain.SessionID]domain.SessionRecord{"p-2": {ID: "p-2", ProjectID: "p", Kind: domain.KindWorker}}
	for _, tt := range []struct {
		name, parentHost string
		want             domain.SessionID
	}{
		{name: "local parent", want: "p-2"},
		{name: "remote parent with a local id twin", parentHost: "h_other"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			child := domain.SessionRecord{ID: "kid", ProjectID: "p", Kind: domain.KindWorker, ParentSessionID: "p-2", ParentHostID: tt.parentHost}
			create := map[string]func(*Service) error{
				"report": func(s *Service) error {
					_, err := s.Create(context.Background(), CreateInput{SessionID: "kid", State: domain.ReportNeedsInput, Note: "stuck"})
					return err
				},
				"contract notice": func(s *Service) error {
					_, err := s.CreateImmediateOnce(context.Background(), CreateInput{SessionID: "kid", State: domain.ReportStuck, Note: "time is up"}, "k")
					return err
				},
			}
			for kind, run := range create {
				st := &fakeStore{session: child, ok: true, others: lookalike}
				if err := run(New(Deps{Store: st})); err != nil {
					t.Fatalf("%s: %v", kind, err)
				}
				if st.created.TargetSessionID != tt.want {
					t.Errorf("%s target = %q, want %q", kind, st.created.TargetSessionID, tt.want)
				}
			}
		})
	}
}
