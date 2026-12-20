package decision

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync"
)

var syncedSeq int64

// syncedAnswer is a person's answer written on peer machine h_b, as it
// arrives by sync: ordering assigned by h_b, stamped after everything local.
func syncedAnswer(callID string, option int) domain.DecisionEntry {
	syncedSeq++
	payload, _ := json.Marshal(domain.DecisionAnsweredPayload{Choice: domain.DecisionChoiceOption, Option: option})
	return domain.DecisionEntry{
		ID: fmt.Sprintf("dent_peer_%d", syncedSeq), Origin: "h_b", OriginSeq: syncedSeq,
		Stamp:  domain.DecisionStamp{WallMS: 9_000_000 + syncedSeq},
		CallID: callID, Kind: domain.DecisionKindAnswered, Payload: payload,
		WrittenAt: time.UnixMilli(9_000_000).UTC(), AuthorKind: domain.DecisionAuthorPerson, AuthorSurface: domain.RequestSurfaceDesktop,
	}
}

func planState(t *testing.T, fixture decisionServiceFixture, session domain.SessionID) domain.PlanFirstState {
	t.Helper()
	record, ok, err := fixture.store.GetSession(context.Background(), session)
	if err != nil || !ok {
		t.Fatalf("get session: %v %v", ok, err)
	}
	return record.PlanFirstState
}

func TestSyncedPlanDeclineWaitsForBlockedApprovalDelivery(t *testing.T) {
	syncedSeq = 0
	fixture := newDecisionService(t)
	if updated, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.loose, domain.PlanFirstPending); err != nil || !updated {
		t.Fatalf("set plan-first state: %v %v", updated, err)
	}
	approval := answeredPlanFirstCall(t, fixture, fixture.loose, 1, "")
	messenger := &blockingDecisionMessenger{
		fakeDecisionMessenger: newFakeDecisionMessenger(), block: fixture.loose,
		started: make(chan struct{}, 1), release: make(chan struct{}),
	}
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
	deliverer.mutationGate = fixture.service.mutationGate
	delivered := make(chan error, 1)
	go func() {
		_, err := deliverer.RunDue(context.Background())
		delivered <- err
	}()
	<-messenger.started

	applied := make(chan error, 1)
	go func() {
		_, err := fixture.service.ApplySyncedEntries(context.Background(), "h_b", []domain.DecisionEntry{syncedAnswer(approval.ID, 3)}, time.UnixMilli(9_000_000))
		applied <- err
	}()
	select {
	case err := <-applied:
		t.Fatalf("the synced decline was stored while the approval delivery held the gate (err %v)", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(messenger.release)
	if err := <-delivered; err != nil {
		t.Fatal(err)
	}
	if err := <-applied; err != nil {
		t.Fatal(err)
	}
	if got := planState(t, fixture, fixture.loose); got != domain.PlanFirstDeclined {
		t.Fatalf("plan-first state = %q, want declined: the earlier approval delivery must not reopen the gate", got)
	}
	call := getDecisionCall(t, fixture, approval.ID)
	if call.Option != 3 {
		t.Fatalf("standing option = %d, want the synced decline", call.Option)
	}
}

func TestSyncedPlanDeclineClosesAnApprovedGate(t *testing.T) {
	syncedSeq = 0
	fixture := newDecisionService(t)
	if _, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.loose, domain.PlanFirstPending); err != nil {
		t.Fatal(err)
	}
	approval := answeredPlanFirstCall(t, fixture, fixture.loose, 1, "")
	if _, err := newTestDeliverer(fixture.store, newFakeDecisionMessenger(), "h_a").RunDue(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := planState(t, fixture, fixture.loose); got != domain.PlanFirstApproved {
		t.Fatalf("setup: plan-first state = %q, want approved", got)
	}
	decline := syncedAnswer(approval.ID, 3)
	if _, err := fixture.service.ApplySyncedEntries(context.Background(), "h_b", []domain.DecisionEntry{decline}, time.UnixMilli(9_000_000)); err != nil {
		t.Fatal(err)
	}
	if got := planState(t, fixture, fixture.loose); got != domain.PlanFirstDeclined {
		t.Fatalf("plan-first state after a synced decline = %q, want declined before any delivery", got)
	}
	// Receiving the same page again changes nothing.
	if _, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.loose, domain.PlanFirstApproved); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.service.ApplySyncedEntries(context.Background(), "h_b", []domain.DecisionEntry{decline}, time.UnixMilli(9_000_000)); err != nil {
		t.Fatal(err)
	}
	if got := planState(t, fixture, fixture.loose); got != domain.PlanFirstApproved {
		t.Fatalf("a duplicate synced answer moved the gate to %q", got)
	}
}

func TestSyncedAnswerToAnotherMachinesPlanCallLeavesLocalSessionAlone(t *testing.T) {
	syncedSeq = 0
	fixture := newDecisionService(t)
	if _, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.loose, domain.PlanFirstPending); err != nil {
		t.Fatal(err)
	}
	// h_b's own plan call, owned by h_b's session that happens to share the
	// local session's id. Its payload is borrowed from a local plan call.
	local := raisePlanFirstCall(t, fixture, fixture.loose)
	if _, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.loose, domain.PlanFirstApproved); err != nil {
		t.Fatal(err)
	}
	entries, err := fixture.store.ListDecisionEntries(context.Background(), local.ID)
	if err != nil {
		t.Fatal(err)
	}
	raised := entries[0]
	raised.ID, raised.Origin, raised.OriginSeq, raised.CallID = "dent_remote_raised", "h_b", 1, "dec_remote_plan"
	raised.Stamp = domain.DecisionStamp{WallMS: 8_000_000}
	syncedSeq = 1
	answer := syncedAnswer("dec_remote_plan", 3)
	if _, err := fixture.service.ApplySyncedEntries(context.Background(), "h_b", []domain.DecisionEntry{raised, answer}, time.UnixMilli(9_000_000)); err != nil {
		t.Fatal(err)
	}
	if got := planState(t, fixture, fixture.loose); got != domain.PlanFirstApproved {
		t.Fatalf("another machine's plan answer moved this machine's session to %q", got)
	}
}

// The plan gate is waited for outside the sync request's guard: a revocation
// waiting on that guard never waits behind an approval delivery.
func TestSyncedApplyEntersTheGuardOnlyAfterThePlanGate(t *testing.T) {
	syncedSeq = 0
	fixture := newDecisionService(t)
	if updated, err := fixture.store.SetSessionPlanFirstState(context.Background(), fixture.loose, domain.PlanFirstPending); err != nil || !updated {
		t.Fatalf("set plan-first state: %v %v", updated, err)
	}
	approval := answeredPlanFirstCall(t, fixture, fixture.loose, 1, "")
	messenger := &blockingDecisionMessenger{
		fakeDecisionMessenger: newFakeDecisionMessenger(), block: fixture.loose,
		started: make(chan struct{}, 1), release: make(chan struct{}),
	}
	deliverer := newTestDeliverer(fixture.store, messenger, "h_a")
	deliverer.mutationGate = fixture.service.mutationGate
	delivered := make(chan error, 1)
	go func() {
		_, err := deliverer.RunDue(context.Background())
		delivered <- err
	}()
	<-messenger.started

	guarded := make(chan struct{}, 1)
	ctx := decisionsync.WithApplyGuard(context.Background(), func(fn func() error) error {
		guarded <- struct{}{}
		return fn()
	})
	applied := make(chan error, 1)
	go func() {
		_, err := fixture.service.ApplySyncedEntries(ctx, "h_b", []domain.DecisionEntry{syncedAnswer(approval.ID, 3)}, time.UnixMilli(9_000_000))
		applied <- err
	}()
	select {
	case <-guarded:
		t.Fatal("the guard was entered while the approval delivery held the plan gate")
	case <-time.After(50 * time.Millisecond):
	}
	close(messenger.release)
	if err := <-delivered; err != nil {
		t.Fatal(err)
	}
	if err := <-applied; err != nil {
		t.Fatal(err)
	}
	if len(guarded) != 1 {
		t.Fatalf("the store write ran inside the guard %d times, want once", len(guarded))
	}
}

// A card answer checks that its call is still waiting and appends under the
// call's gate. A synced answer for that call must take the same gate, or it
// could land between the check and the append, and the card's answer (stamped
// later) would replace the binding answer another machine had recorded.
func TestSyncedAnswerWaitsForTheCallGate(t *testing.T) {
	syncedSeq = 0
	fixture := newDecisionService(t)
	ctx := context.Background()
	call := raiseDecision(t, fixture, fixture.w1)
	unlock, err := fixture.service.mutationGate.acquire(ctx, "call:"+call.ID)
	if err != nil {
		t.Fatal(err)
	}
	applied := make(chan error, 1)
	go func() {
		_, err := fixture.service.ApplySyncedEntries(ctx, "h_b", []domain.DecisionEntry{syncedAnswer(call.ID, 2)}, time.UnixMilli(9_000_000))
		applied <- err
	}()
	select {
	case err := <-applied:
		t.Fatalf("the synced answer was stored while a local answer held the call's gate (err %v)", err)
	case <-time.After(50 * time.Millisecond):
	}
	if still := getDecisionCall(t, fixture, call.ID); still.State != domain.DecisionStateNeedsYou {
		t.Fatalf("call changed under the gate: %+v", still)
	}
	unlock()
	if err := <-applied; err != nil {
		t.Fatal(err)
	}
	if got := getDecisionCall(t, fixture, call.ID); got.State != domain.DecisionStateInProgress || got.Option != 2 {
		t.Fatalf("call after sync = %+v, want the synced answer", got)
	}
}

type failingRestoreStore struct {
	Store
	attempted map[domain.SessionID]bool
}

func (s *failingRestoreStore) SetSessionPlanFirstState(_ context.Context, id domain.SessionID, _ domain.PlanFirstState) (bool, error) {
	s.attempted[id] = true
	if id == "failed" {
		return false, fmt.Errorf("private decision content")
	}
	return true, nil
}

func TestRestorePlanGatesLogsFailureAndContinues(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	store := &failingRestoreStore{attempted: map[domain.SessionID]bool{}}
	service := New(Deps{Store: store})
	holds := map[domain.SessionID]*planHold{
		"failed": {owner: "failed", previous: domain.PlanFirstPending, held: true},
		"other":  {owner: "other", previous: domain.PlanFirstPending, held: true},
	}
	service.restorePlanGates(context.Background(), holds)
	if !store.attempted["failed"] || !store.attempted["other"] {
		t.Fatalf("restore attempts = %v, want both owners", store.attempted)
	}
	if !strings.Contains(output.String(), "restore") || strings.Contains(output.String(), "private decision content") {
		t.Fatalf("restore diagnostic missing or contains private content: %q", output.String())
	}
}

type failedSyncRestoreStore struct {
	Store
	applyResult domain.DecisionApplyResult
	applyErr    error
	sets        int
}

func (s *failedSyncRestoreStore) SetSessionPlanFirstState(ctx context.Context, id domain.SessionID, state domain.PlanFirstState) (bool, error) {
	s.sets++
	if s.sets == 2 {
		return false, fmt.Errorf("restore failed")
	}
	return s.Store.SetSessionPlanFirstState(ctx, id, state)
}

func (s *failedSyncRestoreStore) ApplyDecisionEntries(context.Context, string, []domain.DecisionEntry, time.Time) (domain.DecisionApplyResult, error) {
	return s.applyResult, s.applyErr
}

func TestSyncedApplyPreservesResultWhenRestoreFails(t *testing.T) {
	for _, failApply := range []bool{false, true} {
		t.Run(fmt.Sprintf("apply_error_%v", failApply), func(t *testing.T) {
			fixture := newDecisionService(t)
			ctx := context.Background()
			if _, err := fixture.store.SetSessionPlanFirstState(ctx, fixture.loose, domain.PlanFirstPending); err != nil {
				t.Fatal(err)
			}
			call := raisePlanFirstCall(t, fixture, fixture.loose)
			applyErr := fmt.Errorf("sync failed")
			store := &failedSyncRestoreStore{Store: fixture.store, applyResult: domain.DecisionApplyResult{Duplicates: 1}}
			if failApply {
				store.applyErr = applyErr
			}
			service := New(Deps{Store: store, HostID: "h_a"})
			result, err := service.ApplySyncedEntries(ctx, "h_b", []domain.DecisionEntry{syncedAnswer(call.ID, 3)}, time.Now())
			if failApply && !errors.Is(err, applyErr) {
				t.Fatalf("error = %v, want sync error", err)
			}
			if !failApply && (err != nil || result.Duplicates != 1) {
				t.Fatalf("result = %+v, error = %v", result, err)
			}
			if store.sets != 2 {
				t.Fatalf("state writes = %d, want close and restore", store.sets)
			}
		})
	}
}
