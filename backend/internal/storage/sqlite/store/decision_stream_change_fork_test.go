package store_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

type streamTeams struct {
	*sqlite.Store
	orch, checkout, payments, search, worker domain.SessionID
}

func newStreamTeams(t *testing.T) streamTeams {
	t.Helper()
	s := newTestStore(t)
	seedProject(t, s, "shop")
	named := func(name string, parent domain.SessionID) domain.SessionID {
		return managed(t, s, "shop", func(rec *domain.SessionRecord) { rec.DisplayName, rec.ParentSessionID = name, parent })
	}
	orch := managed(t, s, "shop", func(rec *domain.SessionRecord) { rec.Kind = domain.KindOrchestrator })
	f := streamTeams{Store: s, orch: orch, checkout: named("Checkout", orch), payments: named("Payments", orch), search: named("Search", orch)}
	f.worker = named("worker", f.checkout)
	named("clerk", f.payments)
	named("finder", f.search)
	return f
}

func (f streamTeams) ask(t *testing.T, call, origin string, owner, stream domain.SessionID, name string) {
	t.Helper()
	appendDecision(t, f.Store, decisionRaised("dent_"+call, origin, call, owner, stream, name, testNow), testNow)
}

func (f streamTeams) moveTo(t *testing.T, worker, manager domain.SessionID) int {
	t.Helper()
	changed, err := f.ChangeSessionManager(context.Background(), domain.ManagerChange{Worker: worker, Manager: manager, At: testNow, NoticeID: "n-" + string(manager), LedgerOrigin: "h_a"})
	if err != nil {
		t.Fatal(err)
	}
	return changed.MovedQuestions
}

func wantStream(t *testing.T, s *sqlite.Store, call string, stream domain.SessionID, name string) {
	t.Helper()
	got, ok, err := s.GetDecisionCall(context.Background(), call)
	if err != nil || !ok || got.Raised.StreamSessionID != stream || got.Raised.StreamName != name {
		t.Errorf("%s stands in %q named %q (%v, %v), want %q named %q", call, got.Raised.StreamSessionID, got.Raised.StreamName, ok, err, stream, name)
	}
}

func entryKinds(t *testing.T, s *sqlite.Store, call string) []domain.DecisionEntryKind {
	t.Helper()
	entries, err := s.ListDecisionEntries(context.Background(), call)
	if err != nil {
		t.Fatal(err)
	}
	kinds := make([]domain.DecisionEntryKind, len(entries))
	for i, entry := range entries {
		kinds[i] = entry.Kind
	}
	return kinds
}

func TestAManagerChangeTakesTheWaitingQuestionsAlong(t *testing.T) {
	f := newStreamTeams(t)
	f.ask(t, "waiting", "h_a", f.worker, f.checkout, "Checkout")
	f.ask(t, "answered", "h_a", f.worker, f.checkout, "Checkout")
	f.ask(t, "own", "h_a", f.checkout, f.checkout, "Checkout")
	f.ask(t, "elsewhere", "h_b", f.worker, f.checkout, "Checkout")
	appendDecision(t, f.Store, decisionAnswered("a1", "h_a", "answered", 1, testNow), testNow)

	if moved := f.moveTo(t, f.worker, f.payments); moved != 1 {
		t.Errorf("moved %d questions, want 1", moved)
	}
	wantStream(t, f.Store, "waiting", f.payments, "Payments")
	wantStream(t, f.Store, "answered", f.checkout, "Checkout")
	wantStream(t, f.Store, "own", f.checkout, "Checkout")
	wantStream(t, f.Store, "elsewhere", f.checkout, "Checkout")

	appendDecision(t, f.Store, decisionAnswered("a2", "h_a", "waiting", 1, testNow), testNow)
	if moved := f.moveTo(t, f.worker, f.search); moved != 0 {
		t.Errorf("moved %d answered questions", moved)
	}
	wantStream(t, f.Store, "waiting", f.payments, "Payments")
}

func TestAManagerTakesTheWaitingQuestionsOfItsTeamAlong(t *testing.T) {
	f := newStreamTeams(t)
	f.ask(t, "theirs", "h_a", f.worker, f.checkout, "Checkout")
	f.ask(t, "own", "h_a", f.checkout, f.checkout, "Checkout")
	if moved := f.moveTo(t, f.checkout, f.payments); moved != 2 {
		t.Errorf("moved %d questions, want 2", moved)
	}
	wantStream(t, f.Store, "theirs", f.payments, "Payments")
	wantStream(t, f.Store, "own", f.payments, "Payments")
	f.moveTo(t, f.checkout, "")
	wantStream(t, f.Store, "theirs", f.checkout, "Checkout")
	f.moveTo(t, f.worker, f.orch)
	wantStream(t, f.Store, "theirs", "", "")
}

func TestARefusedManagerChangeMovesNoQuestion(t *testing.T) {
	f := newStreamTeams(t)
	f.ask(t, "waiting", "h_a", f.worker, f.checkout, "Checkout")
	if _, err := f.ChangeSessionManager(context.Background(), domain.ManagerChange{Worker: f.checkout, Manager: f.worker, At: testNow, NoticeID: "n", LedgerOrigin: "h_a"}); err == nil {
		t.Fatal("a loop was accepted")
	}
	if kinds := entryKinds(t, f.Store, "waiting"); len(kinds) != 1 {
		t.Errorf("entries = %v", kinds)
	}
}

func TestAManagerChangeIsNotSavedWithoutItsQuestions(t *testing.T) {
	f := newStreamTeams(t)
	f.ask(t, "waiting", "h_a", f.worker, f.checkout, "Checkout")
	if err := f.ExecForTest(context.Background(), `CREATE TRIGGER refuse_move BEFORE INSERT ON decision_entries WHEN NEW.kind = 'stream_changed' BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ChangeSessionManager(context.Background(), domain.ManagerChange{Worker: f.worker, Manager: f.payments, At: testNow, NoticeID: "n", LedgerOrigin: "h_a"}); err == nil {
		t.Fatal("the change was saved")
	}
	rec, _, err := f.GetSession(context.Background(), f.worker)
	if err != nil || rec.ManagerSessionID != "" {
		t.Errorf("manager = %q, %v", rec.ManagerSessionID, err)
	}
	wantStream(t, f.Store, "waiting", f.checkout, "Checkout")
}

func TestQuestionsThatWaitedBeforeTheUpdateMoveOnce(t *testing.T) {
	ctx := context.Background()
	f := newStreamTeams(t)
	f.ask(t, "waiting", "h_a", f.worker, f.checkout, "Checkout")
	f.ask(t, "elsewhere", "h_b", f.worker, f.checkout, "Checkout")
	change(t, f.Store, f.worker, f.payments)
	wantStream(t, f.Store, "waiting", f.checkout, "Checkout")
	for i, want := range []int{1, 0} {
		moved, err := f.MoveWaitingDecisions(ctx, "h_a", testNow)
		if err != nil || moved != want {
			t.Errorf("pass %d moved %d, %v; want %d", i, moved, err, want)
		}
	}
	wantStream(t, f.Store, "waiting", f.payments, "Payments")
	wantStream(t, f.Store, "elsewhere", f.checkout, "Checkout")
	if moved, err := f.MoveWaitingDecisions(ctx, "", testNow); err != nil || moved != 0 {
		t.Errorf("without an identity: moved %d, %v", moved, err)
	}
}

func TestAQuestionAskedAsItsManagerChangesStartsInTheNewStream(t *testing.T) {
	f := newStreamTeams(t)
	f.moveTo(t, f.worker, f.payments)
	_, call := appendDecision(t, f.Store, decisionRaised("dent_1", "h_a", "late", f.worker, f.checkout, "Checkout", testNow), testNow)
	if call.Raised.StreamSessionID != f.payments {
		t.Errorf("the returned question stands in %q", call.Raised.StreamSessionID)
	}
	wantStream(t, f.Store, "late", f.payments, "Payments")
}

func TestAQuestionThatWaitsAgainStandsInTheNewStream(t *testing.T) {
	f := newStreamTeams(t)
	for _, call := range []string{"outdated", "arrived", "undelivered"} {
		f.ask(t, call, "h_a", f.worker, f.checkout, "Checkout")
		appendDecision(t, f.Store, decisionAnswered("a-"+call, "h_a", call, 1, testNow), testNow)
	}
	if moved := f.moveTo(t, f.worker, f.payments); moved != 0 {
		t.Errorf("moved %d answered questions", moved)
	}
	returned := decisionDelivered("d1", "h_a", "outdated", "a-outdated", f.worker, testNow)
	returned.Payload = mustDecisionJSON(domain.DecisionDeliveredPayload{ForEntry: "a-outdated", Status: domain.DecisionDeliveredOutdated})
	_, call := appendDecision(t, f.Store, returned, testNow)
	if call.State != domain.DecisionStateNeedsYou || call.Raised.StreamSessionID != f.payments {
		t.Errorf("the returned question is %q in %q", call.State, call.Raised.StreamSessionID)
	}
	appendDecision(t, f.Store, decisionDelivered("d2", "h_a", "arrived", "a-arrived", f.worker, testNow), testNow)
	wantStream(t, f.Store, "outdated", f.payments, "Payments")
	for _, call := range []string{"arrived", "undelivered"} {
		wantStream(t, f.Store, call, f.checkout, "Checkout")
		if kinds := entryKinds(t, f.Store, call); slices.Contains(kinds, domain.DecisionKindStreamChanged) {
			t.Errorf("%s: entries = %v", call, kinds)
		}
	}
}

func TestAnotherComputerShowsTheSameStreamFromTheEntriesAlone(t *testing.T) {
	ctx := context.Background()
	f := newStreamTeams(t)
	f.ask(t, "waiting", "h_a", f.worker, f.checkout, "Checkout")
	f.moveTo(t, f.worker, f.payments)
	f.ask(t, "answered", "h_a", f.worker, f.payments, "Payments")
	appendDecision(t, f.Store, decisionAnswered("a1", "h_a", "answered", 1, testNow), testNow)
	f.moveTo(t, f.worker, f.search)
	var entries []domain.DecisionEntry
	for _, call := range []string{"waiting", "answered"} {
		list, err := f.ListDecisionEntries(ctx, call)
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, list...)
	}
	for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
		entries[i], entries[j] = entries[j], entries[i]
	}
	other := newTestStore(t)
	result, err := other.ApplyDecisionEntries(ctx, "h_a", entries, testNow.Add(time.Minute))
	if err != nil || result.Applied != len(entries) {
		t.Fatalf("applied %d of %d, %v", result.Applied, len(entries), err)
	}
	for _, s := range []*sqlite.Store{f.Store, other} {
		wantStream(t, s, "waiting", f.search, "Search")
		wantStream(t, s, "answered", f.payments, "Payments")
	}
}

func TestAStreamStoredByAnOlderVersionIsReadAgain(t *testing.T) {
	ctx := context.Background()
	f := newStreamTeams(t)
	f.ask(t, "waiting", "h_a", f.worker, f.checkout, "Checkout")
	f.moveTo(t, f.worker, f.payments)
	if err := f.ExecForTest(context.Background(), `UPDATE decision_calls SET stream_session_id = ?, stream_name = 'Checkout',
		body = json_set(body, '$.raised.streamSessionId', ?, '$.raised.streamName', 'Checkout') WHERE call_id = 'waiting'`, f.checkout, f.checkout); err != nil {
		t.Fatal(err)
	}
	wantStream(t, f.Store, "waiting", f.checkout, "Checkout")
	for i, want := range []int{1, 0} {
		if n, err := f.BackfillDecisionStreams(ctx); err != nil || n != want {
			t.Errorf("pass %d restored %d, %v; want %d", i, n, err, want)
		}
	}
	wantStream(t, f.Store, "waiting", f.payments, "Payments")
}
