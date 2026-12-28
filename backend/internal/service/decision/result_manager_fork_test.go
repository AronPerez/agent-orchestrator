package decision

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// The new manager holds the worker's next report, the starter may hold an older one.
func TestAResultQuestionIsForTheWorkersManagerOrStarter(t *testing.T) {
	f := newDecisionService(t)
	ctx := context.Background()
	raise := func(caller domain.SessionID, want string) {
		t.Helper()
		input := validRaiseInput()
		input.ResultReportID, input.Options = "rpt_test", nil
		if _, err := f.service.Raise(ctx, Actor{Session: caller}, input); apiCode(err) != want {
			t.Errorf("raised by %s: %v, want code %q", caller, err, want)
		}
	}
	f.service.store = &resultTestStore{Store: f.store, report: domain.ReportRecord{ID: "rpt_test", SessionID: f.w1, State: domain.ReportDone}, latest: domain.SessionDoneReport{ID: "rpt_test"}}
	f.service.workspaceSnapshot = func(context.Context, string, []domain.SessionWorktreeRecord) (string, error) { return "v1", nil }

	raise(f.w2, "DECISION_RESULT_INVALID")
	worker, _, err := f.store.GetSession(ctx, f.w1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ChangeSessionManager(ctx, domain.ManagerChange{Worker: f.w1, Manager: f.w2, At: worker.CreatedAt, NoticeID: "n"}); err != nil {
		t.Fatal(err)
	}
	raise(f.w2, "")
	raise(f.epic, "")
	raise(f.orch, "DECISION_RESULT_INVALID")
}
