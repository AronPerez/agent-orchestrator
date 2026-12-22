package domain

import (
	"encoding/json"
	"math/rand"
	"strings"
	"testing"
	"time"
)

func decisionEntry(t *testing.T, id string, wallMS int64, kind DecisionEntryKind, payload any) DecisionEntry {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return DecisionEntry{
		ID:            id,
		Origin:        "h_a",
		CallID:        "dec_1",
		Kind:          kind,
		Payload:       raw,
		Stamp:         DecisionStamp{WallMS: wallMS},
		WrittenAt:     timeFromMillis(wallMS),
		AuthorKind:    DecisionAuthorPerson,
		AuthorSurface: RequestSurfaceDesktop,
	}
}

func timeFromMillis(ms int64) time.Time { return time.UnixMilli(ms).UTC() }

func TestDeliveryOutcomeFollowsReissuedStandingAnswer(t *testing.T) {
	raised := decisionEntry(t, "r", 1, DecisionKindRaised, validDecisionRaise())
	answer := decisionEntry(t, "copy", 2, DecisionKindAnswered, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 1})
	var err error
	answer.Payload, err = ReissueDecisionPayload(answer.Payload, "original")
	if err != nil {
		t.Fatal(err)
	}
	outcome := decisionEntry(t, "o", 3, DecisionKindOutcome, DecisionOutcomePayload{ForEntry: "original", Text: "Done"})
	call, closed, ok := ReduceDecisionCallForDelivery([]DecisionEntry{outcome, raised, answer})
	if !ok || !closed || call.StandingEntryID != "copy" {
		t.Fatalf("call=%+v closed=%t ok=%t", call, closed, ok)
	}
}

func TestDeliveryOutcomeFollowsLatestOverrule(t *testing.T) {
	decided := decisionEntry(t, "d", 1, DecisionKindDecided, DecisionDecidedPayload{What: "Action"})
	first := decisionEntry(t, "a", 2, DecisionKindOverruled, DecisionOverruledPayload{Note: "Undo"})
	outcome := decisionEntry(t, "o", 3, DecisionKindOutcome, DecisionOutcomePayload{ForEntry: "a", Text: "Done"})
	second := decisionEntry(t, "b", 4, DecisionKindOverruled, DecisionOverruledPayload{Note: "Undo again"})
	entries := []DecisionEntry{decided, first, outcome, second}
	if _, closed, ok := ReduceDecisionCallForDelivery(entries); !ok || closed {
		t.Fatalf("new overrule: closed=%t ok=%t", closed, ok)
	}
	entries = append(entries, decisionEntry(t, "o2", 5, DecisionKindOutcome, DecisionOutcomePayload{ForEntry: "b", Text: "Done again"}))
	if _, closed, ok := ReduceDecisionCallForDelivery(entries); !ok || !closed {
		t.Fatalf("new outcome: closed=%t ok=%t", closed, ok)
	}
}

func TestDecisionSearchTextIncludesTheReasonForTheRecommendation(t *testing.T) {
	raised := validDecisionRaise()
	raised.RecommendWhy = "Rollback stays available."
	call, ok := ReduceDecisionCall([]DecisionEntry{decisionEntry(t, "r", 1, DecisionKindRaised, raised)})
	if !ok || !strings.Contains(call.SearchText(), "Rollback stays available.") {
		t.Fatalf("search text = %q", call.SearchText())
	}
}

func TestReduceDecisionCall(t *testing.T) {
	raised := decisionEntry(t, "r", 1, DecisionKindRaised, validDecisionRaise())
	pick := func(id string, wall int64, option int) DecisionEntry {
		return decisionEntry(t, id, wall, DecisionKindAnswered, DecisionAnsweredPayload{
			Choice: DecisionChoiceOption, Option: option, Note: "n" + id,
		})
	}
	sent := func(id string, wall int64, forEntry string) DecisionEntry {
		return decisionEntry(t, id, wall, DecisionKindDelivered, DecisionDeliveredPayload{
			ForEntry: forEntry, Status: DecisionDeliveredSent, SessionID: "w-1", SessionName: "w-1",
		})
	}
	dismissed := decisionEntry(t, "d", 3, DecisionKindDismissed, DecisionDismissedPayload{Note: "not now"})
	outcome := decisionEntry(t, "o", 6, DecisionKindOutcome, DecisionOutcomePayload{Text: "Shipped in PR 412"})
	staleOutcome := decisionEntry(t, "stale-o", 6, DecisionKindOutcome, DecisionOutcomePayload{ForEntry: "a1", Text: "Finished the first answer"})
	withdrawn := decisionEntry(t, "w", 2, DecisionKindWithdrawn, struct{}{})
	noSession := decisionEntry(t, "ns", 3, DecisionKindDelivered, DecisionDeliveredPayload{
		ForEntry: "a1", Status: DecisionDeliveredNoSession,
	})
	retired := decisionEntry(t, "rt", 8, DecisionKindRetired, DecisionRetiredPayload{Retired: true})
	unretired := decisionEntry(t, "urt", 9, DecisionKindRetired, DecisionRetiredPayload{Retired: false})
	unknown := DecisionEntry{
		ID: "u", Origin: "h_a", CallID: "dec_1", Kind: "asked",
		Payload: json.RawMessage(`{"question":"why"}`), Stamp: DecisionStamp{WallMS: 4}, WrittenAt: timeFromMillis(4),
	}

	tests := []struct {
		name    string
		entries []DecisionEntry
		check   func(*testing.T, DecisionCall)
	}{
		{
			name:    "raised",
			entries: []DecisionEntry{raised},
			check: func(t *testing.T, call DecisionCall) {
				if call.State != DecisionStateNeedsYou || call.Delivery != DecisionDeliveryNone || call.ID != "dec_1" || call.Origin != "h_a" {
					t.Fatalf("call = %+v", call)
				}
			},
		},
		{
			name:    "answered",
			entries: []DecisionEntry{raised, pick("a1", 2, 2)},
			check: func(t *testing.T, call DecisionCall) {
				if call.State != DecisionStateInProgress || call.Option != 2 || call.Note != "na1" || call.StandingEntryID != "a1" || call.StandingKind != DecisionKindAnswered || call.Delivery != DecisionDeliveryPending || call.Redelivery || call.AnswerSurface != RequestSurfaceDesktop || call.ChosenLabel() != "Per-tenant API keys" {
					t.Fatalf("call = %+v", call)
				}
			},
		},
		{
			name:    "delivered",
			entries: []DecisionEntry{raised, pick("a1", 2, 2), sent("s1", 3, "a1")},
			check: func(t *testing.T, call DecisionCall) {
				if call.Delivery != DecisionDeliverySent || call.DeliveredTo != "w-1" {
					t.Fatalf("call = %+v", call)
				}
			},
		},
		{
			name:    "changed pick needs redelivery",
			entries: []DecisionEntry{raised, pick("a1", 2, 2), sent("s1", 3, "a1"), pick("a2", 4, 1)},
			check: func(t *testing.T, call DecisionCall) {
				if call.State != DecisionStateInProgress || call.Option != 1 || call.StandingEntryID != "a2" || call.Delivery != DecisionDeliveryPending || !call.Redelivery {
					t.Fatalf("call = %+v", call)
				}
			},
		},
		{
			name:    "dismissed",
			entries: []DecisionEntry{raised, dismissed},
			check: func(t *testing.T, call DecisionCall) {
				if call.State != DecisionStateDismissed || call.Note != "not now" || call.Choice != "" || call.StandingKind != DecisionKindDismissed || call.Delivery != DecisionDeliveryPending {
					t.Fatalf("call = %+v", call)
				}
			},
		},
		{
			name:    "answer reopens dismissal",
			entries: []DecisionEntry{raised, dismissed, pick("a1", 4, 1)},
			check: func(t *testing.T, call DecisionCall) {
				if call.State != DecisionStateInProgress {
					t.Fatalf("state = %q", call.State)
				}
			},
		},
		{
			name:    "outcome closes",
			entries: []DecisionEntry{raised, pick("a1", 2, 1), outcome},
			check: func(t *testing.T, call DecisionCall) {
				if call.State != DecisionStateDone || call.Outcome != "Shipped in PR 412" || call.ChangedAfterClose {
					t.Fatalf("call = %+v", call)
				}
			},
		},
		{
			name:    "answer after outcome is kept",
			entries: []DecisionEntry{raised, pick("a1", 2, 1), outcome, pick("a2", 7, 2)},
			check: func(t *testing.T, call DecisionCall) {
				if call.State != DecisionStateDone || !call.ChangedAfterClose || call.StandingEntryID != "a2" || call.Delivery != DecisionDeliveryPending {
					t.Fatalf("call = %+v", call)
				}
			},
		},
		{
			name:    "outcome for an older answer does not close the newer answer",
			entries: []DecisionEntry{raised, pick("a1", 2, 1), pick("a2", 4, 2), staleOutcome},
			check: func(t *testing.T, call DecisionCall) {
				if call.State != DecisionStateInProgress || call.StandingEntryID != "a2" || call.Option != 2 || call.Outcome != "" {
					t.Fatalf("call = %+v", call)
				}
			},
		},
		{
			name:    "withdrawn",
			entries: []DecisionEntry{raised, withdrawn},
			check: func(t *testing.T, call DecisionCall) {
				if call.State != DecisionStateWithdrawn || call.ChangedAfterClose {
					t.Fatalf("call = %+v", call)
				}
			},
		},
		{
			name:    "answer after withdrawal is kept",
			entries: []DecisionEntry{raised, withdrawn, pick("a1", 5, 1)},
			check: func(t *testing.T, call DecisionCall) {
				if call.State != DecisionStateWithdrawn || !call.ChangedAfterClose || call.Delivery != DecisionDeliveryPending {
					t.Fatalf("call = %+v", call)
				}
			},
		},
		{
			name:    "no session delivery",
			entries: []DecisionEntry{raised, pick("a1", 2, 1), noSession},
			check: func(t *testing.T, call DecisionCall) {
				if call.Delivery != DecisionDeliveryNoSession {
					t.Fatalf("delivery = %q", call.Delivery)
				}
			},
		},
		{
			name:    "retire then undo",
			entries: []DecisionEntry{raised, pick("a1", 2, 1), outcome, retired, unretired},
			check: func(t *testing.T, call DecisionCall) {
				if call.Retired || call.LastStamp.WallMS != 9 {
					t.Fatalf("call = %+v", call)
				}
			},
		},
		{
			name:    "unknown kind advances stamp",
			entries: []DecisionEntry{raised, unknown},
			check: func(t *testing.T, call DecisionCall) {
				if call.State != DecisionStateNeedsYou || call.LastStamp.WallMS != 4 {
					t.Fatalf("call = %+v", call)
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for seed := int64(0); seed < 6; seed++ {
				entries := append([]DecisionEntry(nil), tc.entries...)
				rand.New(rand.NewSource(seed)).Shuffle(len(entries), func(i, j int) {
					entries[i], entries[j] = entries[j], entries[i]
				})
				call, ok := ReduceDecisionCall(entries)
				if !ok {
					t.Fatalf("seed %d: no call", seed)
				}
				tc.check(t, call)
			}
		})
	}
}

func TestReduceDecisionCallNeedsARaisedEntry(t *testing.T) {
	entry := decisionEntry(t, "a1", 2, DecisionKindAnswered, DecisionAnsweredPayload{
		Choice: DecisionChoiceOption, Option: 1,
	})
	if _, ok := ReduceDecisionCall([]DecisionEntry{entry}); ok {
		t.Fatal("ReduceDecisionCall returned a call without a raised entry")
	}
}

func TestDecisionStateLabelsAndSearchText(t *testing.T) {
	labels := map[DecisionCallState]string{
		DecisionStateNeedsYou:   "Needs you",
		DecisionStateInProgress: "In progress",
		DecisionStateDone:       "Done",
		DecisionStateDismissed:  "Dismissed",
		DecisionStateWithdrawn:  "Withdrawn",
	}
	for state, want := range labels {
		if got := state.Label(); got != want {
			t.Errorf("%q.Label() = %q, want %q", state, got, want)
		}
	}

	raised := validDecisionRaise()
	raised.Reference = "SKY-12"
	call := DecisionCall{Raised: raised, Note: "Rotate monthly", Outcome: "Shipped in PR 412"}
	want := "Which auth scheme should the proxy use?\n" +
		"The connector calls the proxy for each tenant.\n" +
		"OAuth client credentials\n" +
		"Per-tenant API keys\n" +
		"SKY-12\n" +
		"Rotate monthly\n" +
		"Shipped in PR 412"
	if got := call.SearchText(); got != want {
		t.Fatalf("SearchText() = %q, want %q", got, want)
	}
}

func TestReduceKeepsRaisedAutonomyFields(t *testing.T) {
	raised := DecisionRaisedPayload{
		Title: "Close the duplicate PR?", Context: "It repeats an open one.",
		Options: []DecisionOption{
			{Label: "Close it", Consequence: "Branch kept.", Recommended: true},
			{Label: "Keep both", Consequence: "Two reviews."},
		},
		Urgency: DecisionUrgencyBlocking, Kind: "pr_hygiene",
		Prediction:   &DecisionPrediction{Option: 1, Why: "It is a duplicate.", Undo: "Reopen the PR."},
		Reserved:     false,
		AutonomyMode: AutonomyObserve,
		MachineLabel: "m", OwnerSessionID: "w-1", OwnerSessionName: "w-1",
	}
	call, ok := ReduceDecisionCall([]DecisionEntry{decisionEntry(t, "dent_r", 1, DecisionKindRaised, raised)})
	if !ok {
		t.Fatal("call did not reduce")
	}
	if call.Raised.Urgency != DecisionUrgencyBlocking || call.Raised.Kind != "pr_hygiene" || call.Raised.AutonomyMode != AutonomyObserve {
		t.Fatalf("raised fields lost: %+v", call.Raised)
	}
	if call.Raised.Prediction == nil || *call.Raised.Prediction != *raised.Prediction {
		t.Fatalf("prediction lost: %+v", call.Raised.Prediction)
	}
}

func TestRaisedPayloadWithoutAutonomyFieldsStillReduces(t *testing.T) {
	legacy := json.RawMessage(`{"title":"Q?","context":"C","options":[{"label":"A","consequence":"a","recommended":true},{"label":"B","consequence":"b"}],"machineLabel":"m","ownerSessionId":"w-1","ownerSessionName":"w-1"}`)
	entry := DecisionEntry{ID: "dent_r", Origin: "h_a", CallID: "dec_1", Kind: DecisionKindRaised, Payload: legacy, Stamp: DecisionStamp{WallMS: 1}, AuthorKind: DecisionAuthorSession}
	call, ok := ReduceDecisionCall([]DecisionEntry{entry})
	if !ok || call.State != DecisionStateNeedsYou {
		t.Fatalf("legacy call = %+v, %v", call, ok)
	}
	if call.Raised.EffectiveUrgency() != DecisionUrgencyCanWait || call.Raised.Prediction != nil {
		t.Fatalf("legacy defaults wrong: %+v", call.Raised)
	}
	if _, known := call.PredictionAgreed(); known {
		t.Fatal("a call without a prediction has no agreement")
	}
}

func TestPredictionAgreed(t *testing.T) {
	raised := DecisionRaisedPayload{
		Title: "Q?", Context: "C",
		Options: []DecisionOption{
			{Label: "A", Consequence: "a", Recommended: true},
			{Label: "B", Consequence: "b"},
		},
		Kind: "pr_hygiene", Prediction: &DecisionPrediction{Option: 2, Why: "w", Undo: "u"},
		MachineLabel: "m", OwnerSessionID: "w-1", OwnerSessionName: "w-1",
	}
	raisedEntry := decisionEntry(t, "dent_r", 1, DecisionKindRaised, raised)
	cases := []struct {
		name          string
		then          []DecisionEntry
		agreed, known bool
	}{
		{"unanswered", nil, false, false},
		{"agreed", []DecisionEntry{decisionEntry(t, "dent_a", 2, DecisionKindAnswered, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 2})}, true, true},
		{"differed", []DecisionEntry{decisionEntry(t, "dent_a", 2, DecisionKindAnswered, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 1})}, false, true},
		{"something else", []DecisionEntry{decisionEntry(t, "dent_a", 2, DecisionKindAnswered, DecisionAnsweredPayload{Choice: DecisionChoiceOther, Note: "n"})}, false, true},
		{"dismissed", []DecisionEntry{decisionEntry(t, "dent_d", 2, DecisionKindDismissed, DecisionDismissedPayload{})}, false, false},
		{"changed to agree", []DecisionEntry{
			decisionEntry(t, "dent_a", 2, DecisionKindAnswered, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 1}),
			decisionEntry(t, "dent_b", 3, DecisionKindAnswered, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 2}),
		}, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			call, ok := ReduceDecisionCall(append([]DecisionEntry{raisedEntry}, tc.then...))
			if !ok {
				t.Fatal("call did not reduce")
			}
			agreed, known := call.PredictionAgreed()
			if agreed != tc.agreed || known != tc.known {
				t.Fatalf("PredictionAgreed() = %v, %v; want %v, %v", agreed, known, tc.agreed, tc.known)
			}
		})
	}
}

func TestReduceDecisionCallSessionEndedClose(t *testing.T) {
	raised := decisionEntry(t, "r", 1, DecisionKindRaised, validDecisionRaise())
	answer := decisionEntry(t, "a1", 2, DecisionKindAnswered, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 1})
	sent := decisionEntry(t, "s", 3, DecisionKindDelivered, DecisionDeliveredPayload{ForEntry: "a1", Status: DecisionDeliveredSent, SessionID: "w-1"})
	systemClose := decisionEntry(t, "o1", 4, DecisionKindOutcome, DecisionOutcomePayload{
		ForEntry: "a1", Text: DecisionSessionEndedOutcome, Reason: DecisionOutcomeSessionEnded,
	})
	systemClose.AuthorKind, systemClose.AuthorSurface = DecisionAuthorSystem, ""

	call, ok := ReduceDecisionCall([]DecisionEntry{raised, answer, sent, systemClose})
	if !ok || call.State != DecisionStateDone || !call.ClosedBySessionEnd() ||
		call.Outcome != DecisionSessionEndedOutcome || call.OutcomeReason != DecisionOutcomeSessionEnded {
		t.Fatalf("closed = %+v", call)
	}

	// The session came back and said what happened: its outcome replaces the close.
	realOutcome := decisionEntry(t, "o2", 5, DecisionKindOutcome, DecisionOutcomePayload{ForEntry: "a1", Text: "Shipped in PR 9"})
	call, _ = ReduceDecisionCall([]DecisionEntry{raised, answer, sent, systemClose, realOutcome})
	if call.State != DecisionStateDone || call.ClosedBySessionEnd() || call.Outcome != "Shipped in PR 9" || call.OutcomeReason != "" {
		t.Fatalf("replaced = %+v", call)
	}

	// A reason this version does not know reads as a plain outcome.
	future := decisionEntry(t, "o3", 4, DecisionKindOutcome, DecisionOutcomePayload{ForEntry: "a1", Text: "Closed by policy.", Reason: "policy_closed"})
	call, _ = ReduceDecisionCall([]DecisionEntry{raised, answer, sent, future})
	if call.State != DecisionStateDone || call.OutcomeReason != "" || call.Outcome != "Closed by policy." {
		t.Fatalf("unknown reason = %+v", call)
	}
}

func TestReduceDecisionCallKeepsARealOutcomeOverALaterSessionEndedClose(t *testing.T) {
	raised := decisionEntry(t, "r", 1, DecisionKindRaised, validDecisionRaise())
	answer := decisionEntry(t, "a1", 2, DecisionKindAnswered, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 1})
	sent := decisionEntry(t, "s", 3, DecisionKindDelivered, DecisionDeliveredPayload{ForEntry: "a1", Status: DecisionDeliveredSent, SessionID: "w-1"})
	// The person recorded the outcome on a linked machine while it was offline;
	// this machine closed the call when the session ended, and stamped it later.
	realOutcome := decisionEntry(t, "o-real", 4, DecisionKindOutcome, DecisionOutcomePayload{ForEntry: "a1", Text: "Shipped in PR 9"})
	realOutcome.Origin = "h_b"
	systemClose := decisionEntry(t, "o-close", 5, DecisionKindOutcome, DecisionOutcomePayload{
		ForEntry: "a1", Text: DecisionSessionEndedOutcome, Reason: DecisionOutcomeSessionEnded,
	})
	systemClose.AuthorKind, systemClose.AuthorSurface = DecisionAuthorSystem, ""

	for _, order := range [][]DecisionEntry{
		{raised, answer, sent, realOutcome, systemClose},
		{systemClose, sent, realOutcome, answer, raised},
	} {
		call, ok := ReduceDecisionCall(order)
		if !ok || call.State != DecisionStateDone || call.Outcome != "Shipped in PR 9" || call.OutcomeReason != "" {
			t.Fatalf("call = state %s outcome %q reason %q", call.State, call.Outcome, call.OutcomeReason)
		}
	}
}

func TestReduceOutdatedStandingDelivery(t *testing.T) {
	raised := decisionEntry(t, "r", 1, DecisionKindRaised, validDecisionRaise())
	answer := decisionEntry(t, "a", 2, DecisionKindAnswered, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 1, Note: "reviewed"})
	for _, statuses := range [][]string{{"no_session", "outdated", "sent"}, {"no_session", "sent", "outdated"}, {"outdated", "no_session", "sent"}, {"outdated", "sent", "no_session"}, {"sent", "no_session", "outdated"}, {"sent", "outdated", "no_session"}} {
		entries := []DecisionEntry{raised, answer}
		for i, status := range statuses {
			entries = append(entries, decisionEntry(t, status, int64(i+3), DecisionKindDelivered, DecisionDeliveredPayload{ForEntry: "a", Status: status}))
		}
		got, _ := ReduceDecisionCall(entries)
		if got.Delivery != DecisionDeliverySent || got.State != DecisionStateInProgress {
			t.Fatalf("%v: delivery=%s state=%s", statuses, got.Delivery, got.State)
		}
	}
	outdated := decisionEntry(t, "o", 4, DecisionKindDelivered, DecisionDeliveredPayload{ForEntry: "a", Status: "outdated"})
	noSession := decisionEntry(t, "n", 5, DecisionKindDelivered, DecisionDeliveredPayload{ForEntry: "a", Status: "no_session"})
	for _, entries := range [][]DecisionEntry{{raised, answer, outdated, noSession, outdated}, {raised, answer, noSession, outdated}} {
		got, _ := ReduceDecisionCall(entries)
		if got.State != DecisionStateNeedsYou || string(got.Delivery) != "outdated" || got.Choice != DecisionChoiceOption || got.Option != 1 || got.Note != "reviewed" || got.AnsweredAt != answer.WrittenAt {
			t.Fatalf("outdated call = %+v", got)
		}
	}
	for _, tc := range []struct {
		name  string
		entry DecisionEntry
		state DecisionCallState
	}{
		{"new answer", decisionEntry(t, "a2", 6, DecisionKindAnswered, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 2}), DecisionStateInProgress},
		{"dismissed", decisionEntry(t, "d", 6, DecisionKindDismissed, DecisionDismissedPayload{}), DecisionStateDismissed},
		{"outcome", decisionEntry(t, "done", 6, DecisionKindOutcome, DecisionOutcomePayload{ForEntry: "a", Text: "done"}), DecisionStateDone},
		{"withdrawn", decisionEntry(t, "w", 6, DecisionKindWithdrawn, struct{}{}), DecisionStateWithdrawn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := ReduceDecisionCall([]DecisionEntry{raised, answer, outdated, tc.entry})
			if got.State != tc.state {
				t.Fatalf("state=%s, want %s", got.State, tc.state)
			}
		})
	}
}

func TestOutdatedReasonUsesStandingAnswerSeenRevision(t *testing.T) {
	raised := decisionEntry(t, "r", 1, DecisionKindRaised, validDecisionRaise())
	for _, tc := range []struct{ seen, want string }{{"", "not_seen"}, {"v1", "changed"}} {
		answer := decisionEntry(t, "a", 2, DecisionKindAnswered, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 1, SeenResultRevision: tc.seen})
		delivery := decisionEntry(t, "o", 3, DecisionKindDelivered, DecisionDeliveredPayload{ForEntry: "a", Status: DecisionDeliveredOutdated})
		call, _ := ReduceDecisionCall([]DecisionEntry{raised, answer, delivery})
		if call.ResultOutdatedReason != tc.want {
			t.Fatalf("seen=%q reason=%q", tc.seen, call.ResultOutdatedReason)
		}
	}
}

func TestOutdatedReturnTimeUsesEarliestStandingDelivery(t *testing.T) {
	raised := decisionEntry(t, "r", 1, DecisionKindRaised, validDecisionRaise())
	answer := decisionEntry(t, "copy", 2, DecisionKindAnswered, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 1})
	var err error
	answer.Payload, err = ReissueDecisionPayload(answer.Payload, "original")
	if err != nil {
		t.Fatal(err)
	}
	early := decisionEntry(t, "outdated-early", 3, DecisionKindDelivered, DecisionDeliveredPayload{ForEntry: "original", Status: DecisionDeliveredOutdated})
	late := decisionEntry(t, "outdated-late", 5, DecisionKindDelivered, DecisionDeliveredPayload{ForEntry: "copy", Status: DecisionDeliveredOutdated})
	for _, entries := range [][]DecisionEntry{{raised, answer, early, late, early}, {late, answer, early, raised}} {
		call, _ := ReduceDecisionCall(entries)
		if call.State != DecisionStateNeedsYou || call.ResultOutdatedAt == nil || !call.ResultOutdatedAt.Equal(early.WrittenAt) {
			t.Fatalf("call=%+v", call)
		}
	}
	for _, last := range []DecisionEntry{
		decisionEntry(t, "sent", 6, DecisionKindDelivered, DecisionDeliveredPayload{ForEntry: "copy", Status: DecisionDeliveredSent}),
		decisionEntry(t, "new", 6, DecisionKindAnswered, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 2}),
		decisionEntry(t, "outcome", 6, DecisionKindOutcome, DecisionOutcomePayload{ForEntry: "copy", Text: "Done"}),
		decisionEntry(t, "withdrawn", 6, DecisionKindWithdrawn, struct{}{}),
	} {
		call, _ := ReduceDecisionCall([]DecisionEntry{raised, answer, early, late, last})
		if call.ResultOutdatedAt != nil {
			t.Fatalf("%s: outdated time=%v", last.Kind, call.ResultOutdatedAt)
		}
	}
}

func TestOutdatedDeliveryFollowsReissuedStandingAnswer(t *testing.T) {
	raised := decisionEntry(t, "raised", 1, DecisionKindRaised, validDecisionRaise())
	answer := decisionEntry(t, "answer-copy", 2, DecisionKindAnswered, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 1, Note: "earlier"})
	var err error
	answer.Payload, err = ReissueDecisionPayload(answer.Payload, "answer-original")
	if err != nil {
		t.Fatal(err)
	}
	delivery := decisionEntry(t, "outdated", 3, DecisionKindDelivered, DecisionDeliveredPayload{ForEntry: "answer-original", Status: DecisionDeliveredOutdated})
	for _, entries := range [][]DecisionEntry{{raised, answer, delivery}, {delivery, answer, raised}} {
		call, ok := ReduceDecisionCall(entries)
		if !ok || call.State != DecisionStateNeedsYou || call.StandingEntryID != "answer-copy" || call.Delivery != DecisionDeliveryOutdated || call.Note != "earlier" {
			t.Fatalf("call=%+v ok=%t", call, ok)
		}
	}
}

func TestNewerOverruleSupersedesOutdatedAnswer(t *testing.T) {
	decided := decisionEntry(t, "decided", 1, DecisionKindDecided, validDecided())
	answer := decisionEntry(t, "answer", 2, DecisionKindAnswered, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 1})
	outdated := decisionEntry(t, "outdated", 3, DecisionKindDelivered, DecisionDeliveredPayload{ForEntry: "answer", Status: DecisionDeliveredOutdated})
	overrule := decisionEntry(t, "overrule", 4, DecisionKindOverruled, DecisionOverruledPayload{Note: "Use another approach."})
	for _, entries := range [][]DecisionEntry{{decided, answer, outdated, overrule}, {overrule, outdated, answer, decided}} {
		call, ok := ReduceDecisionCall(entries)
		if !ok || call.State != DecisionStateInProgress || call.StandingEntryID != "overrule" || call.StandingKind != DecisionKindOverruled || call.Delivery != DecisionDeliveryPending || call.ResultOutdatedAt != nil || call.ResultOutdatedReason != "" {
			t.Fatalf("call=%+v ok=%t", call, ok)
		}
	}
}
