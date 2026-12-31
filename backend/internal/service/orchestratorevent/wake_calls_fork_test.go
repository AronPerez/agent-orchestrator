package orchestratorevent

import (
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestALocalWakeSendsAChoiceToADecisionCall(t *testing.T) {
	r := newOutcomeRig(t)
	worker := r.session(domain.KindWorker)
	if _, err := r.followUps().Create(r.ctx, CreateFollowUpInput{SessionID: r.orchestratorID(), WorkerID: worker, State: "done", Instruction: "release it"}); err != nil {
		t.Fatal(err)
	}
	r.report(worker, domain.ReportDone, "PR ready")
	r.runDue()
	if len(r.delivery.sent) != 1 {
		t.Fatalf("submissions = %+v", r.delivery.sent)
	}
	got := r.delivery.sent[0].message
	if want := "ao decision raise"; !strings.Contains(got, want) || strings.Contains(got, "ask-the-user question tool") {
		t.Fatalf("wake must route all human questions to %q:\n%s", want, got)
	}
}
