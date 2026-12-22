package decision

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
)

// remoteCall stores a call raised on another machine (h_b, "laptop") by its
// session "w-1", which shares an id with a session on this machine.
func remoteCall(t *testing.T, fixture decisionServiceFixture, callID string, kind domain.DecisionEntryKind, payload any) domain.DecisionCall {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	vector, err := fixture.store.DecisionVector(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	entry := domain.DecisionEntry{
		ID: "dent_" + callID, Origin: "h_b", OriginSeq: vector["h_b"] + 1, Stamp: domain.DecisionStamp{WallMS: 900_000},
		CallID: callID, Kind: kind, Payload: raw, WrittenAt: time.UnixMilli(900_000).UTC(),
		AuthorKind: domain.DecisionAuthorSession, AuthorSession: fixture.w1,
	}
	res, err := fixture.service.ApplySyncedEntries(context.Background(), "h_b", []domain.DecisionEntry{entry}, time.UnixMilli(900_000))
	if err != nil || len(res.Calls) != 1 {
		t.Fatalf("store remote call: %+v, %v", res, err)
	}
	return res.Calls[0]
}

func remoteRaised(t *testing.T, fixture decisionServiceFixture) domain.DecisionCall {
	payload := domain.DecisionRaisedPayload{
		Title: "Which cache?", Context: "Remote call.", MachineLabel: "laptop",
		Options:        []domain.DecisionOption{{Label: "A", Consequence: "a", Recommended: true}, {Label: "B", Consequence: "b"}},
		OwnerSessionID: fixture.w1, OwnerSessionName: "w-1",
	}
	return remoteCall(t, fixture, "dec_remote", domain.DecisionKindRaised, payload)
}

func remoteDecided(t *testing.T, fixture decisionServiceFixture) domain.DecisionCall {
	payload := domain.DecisionDecidedPayload{
		What: "Use the queue", Why: "It exists", Undo: "Revert", Kind: "design",
		MachineLabel: "laptop", OwnerSessionID: fixture.w1, OwnerSessionName: "w-1",
	}
	return remoteCall(t, fixture, "dec_remote_decided", domain.DecisionKindDecided, payload)
}

func assertOtherMachine(t *testing.T, err error) {
	t.Helper()
	assertAPICode(t, err, "DECISION_OTHER_MACHINE")
	var apiErr *apierr.Error
	_ = errors.As(err, &apiErr)
	if !strings.Contains(apiErr.Message, "This call belongs to a session on laptop. Only that session can do this.") {
		t.Fatalf("message = %q", apiErr.Message)
	}
}

func TestWithdrawOnAnotherMachinesCallNamesTheMachine(t *testing.T) {
	fixture := newDecisionService(t)
	call := remoteRaised(t, fixture)
	_, err := fixture.service.Withdraw(context.Background(), Actor{Session: fixture.w1}, call.ID)
	assertOtherMachine(t, err)
}

func TestOutcomeBySessionOnAnotherMachinesCallNamesTheMachine(t *testing.T) {
	fixture := newDecisionService(t)
	call := remoteRaised(t, fixture)
	answered, err := fixture.service.Answer(context.Background(), Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, AnswerInput{Choice: domain.DecisionChoiceOption, Option: 1})
	if err != nil {
		t.Fatal(err)
	}
	_, err = fixture.service.RecordOutcome(context.Background(), Actor{Session: fixture.w1}, call.ID, OutcomeInput{ForEntry: answered.StandingEntryID, Text: "done"})
	assertOtherMachine(t, err)

	decided := remoteDecided(t, fixture)
	_, err = fixture.service.RecordOutcome(context.Background(), Actor{Session: fixture.w1}, decided.ID, OutcomeInput{Text: "not done"})
	assertOtherMachine(t, err)
}

func TestCarriedOutOnAnotherMachinesCallNamesTheMachine(t *testing.T) {
	fixture := newDecisionService(t)
	decided := remoteDecided(t, fixture)
	_, err := fixture.service.CarriedOut(context.Background(), Actor{Session: fixture.w1}, decided.ID)
	assertOtherMachine(t, err)
}

func TestSameMachineNonOwnerStillGetsNotOwner(t *testing.T) {
	fixture := newDecisionService(t)
	call, err := fixture.service.Raise(context.Background(), Actor{Session: fixture.w1}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	_, err = fixture.service.Withdraw(context.Background(), Actor{Session: fixture.w2}, call.ID)
	assertAPICode(t, err, "DECISION_NOT_OWNER")
}

func TestPersonMayAnswerAndOverruleAnotherMachinesCall(t *testing.T) {
	fixture := newDecisionService(t)
	call := remoteRaised(t, fixture)
	if _, err := fixture.service.Answer(context.Background(), Actor{Surface: domain.RequestSurfaceDesktop}, call.ID, AnswerInput{Choice: domain.DecisionChoiceOption, Option: 2}); err != nil {
		t.Fatalf("answer another machine's call: %v", err)
	}
	decided := remoteDecided(t, fixture)
	overruled, err := fixture.service.Overrule(context.Background(), Actor{Surface: domain.RequestSurfaceDesktop}, decided.ID, "Do the other thing")
	if err != nil {
		t.Fatalf("overrule another machine's decision: %v", err)
	}
	if overruled.Origin != "h_b" || overruled.Delivery != domain.DecisionDeliveryPending {
		t.Fatalf("overruled = origin %s delivery %s, want h_b and pending until the owner delivers", overruled.Origin, overruled.Delivery)
	}
}

func TestDecisionLookupByIDs(t *testing.T) {
	fixture := newDecisionService(t)
	local, err := fixture.service.Raise(context.Background(), Actor{Session: fixture.w1}, validRaiseInput())
	if err != nil {
		t.Fatal(err)
	}
	remote := remoteRaised(t, fixture)
	calls, err := fixture.service.Lookup(context.Background(), []string{remote.ID, "dec_unknown", local.ID, remote.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 || calls[0].ID != remote.ID || calls[1].ID != local.ID {
		t.Fatalf("lookup = %d calls %+v", len(calls), calls)
	}
	ids := make([]string, MaxDecisionLookupIDs+1)
	for i := range ids {
		ids[i] = fmt.Sprintf("dec_%d", i)
	}
	_, err = fixture.service.Lookup(context.Background(), ids)
	assertAPICode(t, err, "DECISION_IDS_TOO_MANY")
}

func TestLookupResultFreshnessIsBoundedAndShared(t *testing.T) {
	ctx := context.Background()
	f := newDecisionService(t)
	f.service.store = &resultTestStore{Store: f.store, report: domain.ReportRecord{ID: "rpt_test", SessionID: f.w1, State: domain.ReportDone}, latest: domain.SessionDoneReport{ID: "rpt_test"}}
	calls := 0
	f.service.workspaceSnapshot = func(context.Context, string, []domain.SessionWorktreeRecord) (string, error) {
		calls++
		return "v1", nil
	}
	var ids []string
	for range 3 {
		input := validRaiseInput()
		input.ResultReportID = "rpt_test"
		input.Options = nil
		call, err := f.service.Raise(ctx, Actor{Session: f.epic}, input)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, call.ID)
	}
	if _, err := f.service.Withdraw(ctx, Actor{Session: f.epic}, ids[2]); err != nil {
		t.Fatal(err)
	}
	calls = 0
	got, err := f.service.Lookup(ctx, ids)
	if err != nil || calls != 1 || len(got) != 3 || got[0].ResultFreshness != "current" || got[1].ResultFreshness != "current" || got[2].ResultFreshness != "unknown" {
		t.Fatalf("lookup=%+v captures=%d err=%v", got, calls, err)
	}
	f.service.workspaceSnapshot = func(ctx context.Context, _ string, _ []domain.SessionWorktreeRecord) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	}
	start := time.Now()
	got, err = f.service.Lookup(ctx, ids)
	if err != nil || time.Since(start) > 3*time.Second || got[0].ResultFreshness != "unknown" || got[1].ResultFreshness != "unknown" {
		t.Fatalf("slow lookup=%+v err=%v", got, err)
	}
}
