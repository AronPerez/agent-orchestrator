package report

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

func TestCreateChecksTheAwaitedSession(t *testing.T) {
	sessions := map[domain.SessionID]domain.SessionRecord{
		"p-2":    {ID: "p-2", ProjectID: "p", Kind: domain.KindWorker},
		"p-3":    {ID: "p-3", ProjectID: "p", Kind: domain.KindWorker, IsTerminated: true},
		"q-1":    {ID: "q-1", ProjectID: "q", Kind: domain.KindWorker},
		"p-orch": {ID: "p-orch", ProjectID: "p", Kind: domain.KindOrchestrator},
	}
	for _, tt := range []struct {
		name          string
		state         domain.ReportState
		on            domain.SessionID
		code, message string
	}{
		{name: "a running session", state: domain.ReportWaiting, on: "p-2"},
		{name: "the orchestrator", state: domain.ReportWaiting, on: "p-orch"},
		{name: "no session", state: domain.ReportWaiting},
		{name: "with another state", state: domain.ReportDone, on: "p-2", code: "REPORT_WAITING_ON_INVALID", message: "--on goes only with --waiting"},
		{name: "itself", state: domain.ReportWaiting, on: "p-1", code: "REPORT_WAITING_ON_INVALID", message: "A session can't wait for itself"},
		{name: "unknown", state: domain.ReportWaiting, on: "p-9", code: "SESSION_NOT_FOUND", message: "Unknown session"},
		{name: "ended", state: domain.ReportWaiting, on: "p-3", code: "REPORT_WAITING_ON_INVALID", message: "That session has ended"},
		{name: "another project", state: domain.ReportWaiting, on: "q-1", code: "REPORT_WAITING_ON_INVALID", message: "That session is in another project"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st := &fakeStore{session: domain.SessionRecord{ID: "p-1", ProjectID: "p", Kind: domain.KindWorker}, ok: true, others: sessions}
			_, err := New(Deps{Store: st}).Create(context.Background(), CreateInput{SessionID: "p-1", State: tt.state, Note: "x", WaitingOnSessionID: tt.on})
			if tt.code == "" {
				if err != nil || st.created.WaitingOnSessionID != tt.on {
					t.Fatalf("created = %+v, %v; want it waiting on %q", st.created, err, tt.on)
				}
				return
			}
			var apiErr *apierr.Error
			if !errors.As(err, &apiErr) || apiErr.Code != tt.code || apiErr.Message != tt.message {
				t.Fatalf("err = %v, want %s %q", err, tt.code, tt.message)
			}
			if st.created.ID != "" {
				t.Fatalf("a refused report was stored: %+v", st.created)
			}
		})
	}
}
