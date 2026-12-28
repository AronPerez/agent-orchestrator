package domain

import (
	"testing"
	"time"
)

func TestManagerIsTheChosenOneElseTheLocalStarter(t *testing.T) {
	for name, tc := range map[string]struct {
		session SessionRecord
		want    SessionID
	}{
		"nobody":                   {},
		"starter":                  {session: SessionRecord{ParentSessionID: "a"}, want: "a"},
		"starter elsewhere":        {session: SessionRecord{ParentSessionID: "a", ParentHostID: "h"}},
		"chosen":                   {session: SessionRecord{ParentSessionID: "a", ManagerSessionID: "b"}, want: "b"},
		"chosen, starter is away":  {session: SessionRecord{ParentSessionID: "a", ParentHostID: "h", ManagerSessionID: "b"}, want: "b"},
		"chosen, started by users": {session: SessionRecord{StartedByUser: true, ManagerSessionID: "b"}, want: "b"},
	} {
		if got := tc.session.Manager(); got != tc.want {
			t.Errorf("%s: manager = %q, want %q", name, got, tc.want)
		}
	}
}

func TestOnlyARunningSessionTakesReports(t *testing.T) {
	for name, tc := range map[string]struct {
		session SessionRecord
		want    bool
	}{
		"running": {SessionRecord{Activity: Activity{State: ActivityActive}}, true},
		"idle":    {SessionRecord{Activity: Activity{State: ActivityIdle}}, true},
		"exited":  {SessionRecord{Activity: Activity{State: ActivityExited}}, false},
		"closed":  {SessionRecord{IsTerminated: true}, false},
	} {
		if got := tc.session.TakesReports(); got != tc.want {
			t.Errorf("%s: takes reports = %v, want %v", name, got, tc.want)
		}
	}
}

func TestManagerChangeNoticesNameWhoGetsTheReports(t *testing.T) {
	change := ManagerChange{NoticeID: "n", At: time.Unix(1, 0)}
	worker := SessionRecord{ID: "p-1", Kind: KindWorker, DisplayName: "Fix login"}
	manager := &SessionRecord{ID: "p-2", Kind: KindWorker, DisplayName: "QA manager"}
	orchestrator := &SessionRecord{ID: "p-9", Kind: KindOrchestrator, DisplayName: "p orchestrator"}
	toWorker := func(who string) string {
		return "p-1: Your manager changed. From now on you report to " + who + ". Your task stays the same."
	}
	for name, tc := range map[string]struct {
		manager, orchestrator *SessionRecord
		want                  []string
	}{
		"a manager": {manager: manager, orchestrator: orchestrator,
			want: []string{toWorker("QA manager (p-2)"), "p-2: Fix login (p-1) now reports to you."}},
		"an orchestrator": {manager: orchestrator,
			want: []string{toWorker("Orchestrator (p-9)"), "p-9: Fix login (p-1) now reports to you."}},
		"none, an orchestrator runs": {orchestrator: orchestrator, want: []string{toWorker("Orchestrator (p-9)")}},
		"none at all":                {},
	} {
		var got []string
		for _, notice := range ManagerChangeNotices(change, worker, tc.manager, tc.orchestrator) {
			got = append(got, string(notice.Receiver)+": "+notice.Message)
		}
		if len(got) != len(tc.want) {
			t.Fatalf("%s: notices = %q, want %q", name, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("%s: notice = %q, want %q", name, got[i], tc.want[i])
			}
		}
	}
}
