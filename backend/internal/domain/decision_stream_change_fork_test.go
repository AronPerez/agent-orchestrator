package domain

import (
	"math/rand"
	"testing"
)

func streamTeam() []SessionRecord {
	return []SessionRecord{
		{ID: "orch", Kind: KindOrchestrator},
		{ID: "checkout", ParentSessionID: "orch", Kind: KindWorker, DisplayName: "Checkout"},
		{ID: "payments", ParentSessionID: "orch", Kind: KindWorker, DisplayName: "Payments"},
		{ID: "search", ParentSessionID: "orch", Kind: KindWorker},
		{ID: "lead", ParentSessionID: "checkout", Kind: KindWorker},
		{ID: "worker", ParentSessionID: "lead", Kind: KindWorker},
		{ID: "stays", ParentSessionID: "checkout", Kind: KindWorker},
		{ID: "clerk", ParentSessionID: "payments", Kind: KindWorker},
		{ID: "finder", ParentSessionID: "search", Kind: KindWorker},
		{ID: "remote", ParentHostID: "h_b", ParentSessionID: "checkout", Kind: KindWorker},
		{ID: "orphan", ParentSessionID: "gone", Kind: KindWorker},
	}
}

func underManager(sessions []SessionRecord, id, manager SessionID) []SessionRecord {
	out := append([]SessionRecord(nil), sessions...)
	for i := range out {
		if out[i].ID == id {
			out[i].ManagerSessionID = manager
		}
	}
	return out
}

func waitingFrom(owner, stream SessionID) DecisionCall {
	return DecisionCall{ID: "dec_1", State: DecisionStateNeedsYou, Raised: DecisionRaisedPayload{ProjectID: "p", OwnerSessionID: owner, StreamSessionID: stream}}
}

func TestDecisionStreamFollowsTheManager(t *testing.T) {
	moved := underManager(streamTeam(), "worker", "payments")
	for _, tc := range []struct {
		name     string
		sessions []SessionRecord
		raiser   SessionID
		want     SessionID
	}{
		{"asked after the change", moved, "worker", "payments"},
		{"back under the starter", underManager(moved, "worker", ""), "worker", "checkout"},
		{"with its manager", underManager(streamTeam(), "lead", "payments"), "worker", "payments"},
		{"directly under the orchestrator", underManager(streamTeam(), "worker", "orch"), "worker", ""},
		{"started from another computer", streamTeam(), "remote", ""},
		{"started from another computer, given a manager", underManager(streamTeam(), "remote", "payments"), "remote", "payments"},
		{"a new manager without other workers", underManager(streamTeam(), "worker", "orphan"), "worker", "orphan"},
	} {
		got, ok := DeriveDecisionStream(tc.raiser, tc.sessions)
		if got.ID != tc.want || ok != (tc.want != "") {
			t.Errorf("%s: stream = %q, %v; want %q", tc.name, got.ID, ok, tc.want)
		}
	}
}

func TestDecisionStreamChangeForAWaitingQuestion(t *testing.T) {
	moved := underManager(streamTeam(), "worker", "payments")
	alone := underManager(underManager(streamTeam(), "lead", "payments"), "stays", "payments")
	outside := underManager(streamTeam(), "worker", "orch")
	answered, decided := waitingFrom("worker", "checkout"), waitingFrom("worker", "checkout")
	answered.State, decided.State = DecisionStateInProgress, DecisionStateDecided
	for _, tc := range []struct {
		name     string
		sessions []SessionRecord
		call     DecisionCall
		changes  bool
		stream   SessionID
		title    string
	}{
		{"its worker moved", moved, waitingFrom("worker", "checkout"), true, "payments", "Payments"},
		{"its manager moved", underManager(streamTeam(), "lead", "search"), waitingFrom("worker", "checkout"), true, "search", "search"},
		{"the change was taken back", underManager(moved, "worker", ""), waitingFrom("worker", "payments"), true, "checkout", "Checkout"},
		{"its worker is under no team", outside, waitingFrom("worker", "checkout"), true, "", ""},
		{"its worker was under no team", moved, waitingFrom("worker", ""), true, "payments", "Payments"},
		{"nothing changed", streamTeam(), waitingFrom("worker", "checkout"), false, "", ""},
		{"already under no team", outside, waitingFrom("worker", ""), false, "", ""},
		{"a manager whose last worker left", alone, waitingFrom("checkout", "checkout"), false, "", ""},
		{"a manager that asked before it had workers", streamTeam(), waitingFrom("checkout", ""), true, "checkout", "Checkout"},
		{"no longer waiting", moved, answered, false, "", ""},
		{"decided for the person", moved, decided, false, "", ""},
		{"a manager that is gone", streamTeam(), waitingFrom("orphan", "gone"), false, "", ""},
		{"an asking session that is gone", streamTeam(), waitingFrom("nobody", "checkout"), false, "", ""},
		{"a new manager whose starter is gone", underManager(streamTeam(), "worker", "orphan"), waitingFrom("worker", "checkout"), true, "orphan", "orphan"},
		{"a team that is gone", underManager(streamTeam(), "worker", "orphan"), waitingFrom("worker", "gone"), false, "", ""},
	} {
		got, changes := NewDecisionStreams(tc.sessions).ChangeFor(tc.call)
		if changes != tc.changes {
			t.Errorf("%s: changes = %v, want %v", tc.name, changes, tc.changes)
			continue
		}
		if changes && (got.StreamSessionID == nil || *got.StreamSessionID != tc.stream || got.StreamName != tc.title) {
			t.Errorf("%s: change = %+v, want %q named %q", tc.name, got, tc.stream, tc.title)
		}
	}
}

func TestAStreamChangeCountsOnlyWhileTheQuestionWaits(t *testing.T) {
	question := validDecisionRaise()
	question.StreamSessionID, question.StreamName = "checkout", "Checkout"
	raised := decisionEntry(t, "r", 1, DecisionKindRaised, question)
	moveTo := func(id string, wall int64, stream SessionID, name string) DecisionEntry {
		entry := decisionEntry(t, id, wall, DecisionKindStreamChanged, DecisionStreamChangedPayload{StreamSessionID: &stream, StreamName: name})
		entry.AuthorKind, entry.AuthorSurface = DecisionAuthorSystem, ""
		return entry
	}
	answer := func(id string, wall int64) DecisionEntry {
		return decisionEntry(t, id, wall, DecisionKindAnswered, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 1})
	}
	delivered := func(id string, wall int64, forEntry, status string) DecisionEntry {
		return decisionEntry(t, id, wall, DecisionKindDelivered, DecisionDeliveredPayload{ForEntry: forEntry, Status: status, SessionID: "worker"})
	}
	decided := decisionEntry(t, "d", 1, DecisionKindDecided, DecisionDecidedPayload{What: "Action", StreamSessionID: "checkout", StreamName: "Checkout"})
	for _, tc := range []struct {
		name    string
		entries []DecisionEntry
		stream  SessionID
		title   string
		state   DecisionCallState
	}{
		{"waiting", []DecisionEntry{raised, moveTo("m", 2, "payments", "Payments")}, "payments", "Payments", DecisionStateNeedsYou},
		{"moved, answered, moved", []DecisionEntry{raised, moveTo("m1", 2, "payments", "Payments"), answer("a", 3), moveTo("m2", 4, "search", "Search")}, "payments", "Payments", DecisionStateInProgress},
		{"answered before the change", []DecisionEntry{raised, answer("a", 2), moveTo("m", 3, "payments", "Payments")}, "checkout", "Checkout", DecisionStateInProgress},
		{"dismissed before the change", []DecisionEntry{raised, decisionEntry(t, "x", 2, DecisionKindDismissed, DecisionDismissedPayload{}), moveTo("m", 3, "payments", "Payments")}, "checkout", "Checkout", DecisionStateDismissed},
		{"withdrawn before the change", []DecisionEntry{raised, decisionEntry(t, "x", 2, DecisionKindWithdrawn, struct{}{}), moveTo("m", 3, "payments", "Payments")}, "checkout", "Checkout", DecisionStateWithdrawn},
		{"closed before the change", []DecisionEntry{raised, decisionEntry(t, "x", 2, DecisionKindOutcome, DecisionOutcomePayload{Text: "Done"}), moveTo("m", 3, "payments", "Payments")}, "checkout", "Checkout", DecisionStateDone},
		{"decided for the person", []DecisionEntry{decided, moveTo("m", 2, "payments", "Payments")}, "checkout", "Checkout", DecisionStateDecided},
		{"taken back", []DecisionEntry{raised, moveTo("m1", 2, "payments", "Payments"), moveTo("m2", 3, "checkout", "Checkout")}, "checkout", "Checkout", DecisionStateNeedsYou},
		{"under no team", []DecisionEntry{raised, moveTo("m", 2, "", "")}, "", "", DecisionStateNeedsYou},
		{"waiting again for a changed result", []DecisionEntry{raised, answer("a", 2), delivered("o", 3, "a", DecisionDeliveredOutdated), moveTo("m", 4, "payments", "Payments")}, "payments", "Payments", DecisionStateNeedsYou},
		{"answered again", []DecisionEntry{raised, answer("a", 2), delivered("o", 3, "a", DecisionDeliveredOutdated), answer("b", 4), moveTo("m", 5, "payments", "Payments")}, "checkout", "Checkout", DecisionStateInProgress},
		{"an answer that arrived", []DecisionEntry{raised, answer("a", 2), delivered("s", 3, "a", DecisionDeliveredSent), moveTo("m", 4, "payments", "Payments")}, "checkout", "Checkout", DecisionStateInProgress},
		{"no stream named", []DecisionEntry{raised, decisionEntry(t, "m", 2, DecisionKindStreamChanged, map[string]string{"later": "field"})}, "checkout", "Checkout", DecisionStateNeedsYou},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 20 {
				call, ok := ReduceDecisionCall(tc.entries)
				if !ok || call.State != tc.state || call.Raised.StreamSessionID != tc.stream || call.Raised.StreamName != tc.title {
					t.Fatalf("stream = %q named %q, state %q, ok %v; want %q named %q, %q", call.Raised.StreamSessionID, call.Raised.StreamName, call.State, ok, tc.stream, tc.title, tc.state)
				}
				if call.RaisedAt != timeFromMillis(1) {
					t.Fatalf("raised at %v", call.RaisedAt)
				}
				rand.Shuffle(len(tc.entries), func(i, j int) { tc.entries[i], tc.entries[j] = tc.entries[j], tc.entries[i] })
			}
		})
	}
}
