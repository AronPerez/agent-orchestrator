package domain

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

func threeOptionRaise() DecisionRaisedPayload {
	return DecisionRaisedPayload{
		Title:   "Which checks should run?",
		Context: "The release is on Friday.",
		Options: []DecisionOption{
			{Label: "Unit", Consequence: "Two minutes.", Recommended: true},
			{Label: "Browser", Consequence: "Ten minutes."},
			{Label: "Load", Consequence: "An hour."},
		},
	}
}

func severalAnswer(options ...int) DecisionAnsweredPayload {
	return DecisionAnsweredPayload{Choice: DecisionChoiceSeveral, Options: options}
}

func reducedChoices(t *testing.T, raised DecisionRaisedPayload, more ...DecisionEntry) DecisionCall {
	t.Helper()
	entries := append([]DecisionEntry{decisionEntry(t, "r", 1, DecisionKindRaised, raised)}, more...)
	call, ok := ReduceDecisionCall(entries)
	if !ok {
		t.Fatal("call did not reduce")
	}
	return call
}

func TestAnswerWithSeveralOptionsKeepsEveryOne(t *testing.T) {
	call := reducedChoices(t, threeOptionRaise(), decisionEntry(t, "a", 2, DecisionKindAnswered, severalAnswer(1, 3)))

	if call.Choice != DecisionChoiceSeveral || !slices.Equal(call.ChosenOptions, []int{1, 3}) || call.Option != 0 {
		t.Fatalf("choice=%q chosen=%v option=%d", call.Choice, call.ChosenOptions, call.Option)
	}
	if got := call.ChosenLabel(); got != "Unit; Load" {
		t.Fatalf("chosen label = %q", got)
	}
	for _, label := range []string{"Unit", "Load"} {
		if !strings.Contains(call.SearchText(), label) {
			t.Fatalf("search text misses %q: %q", label, call.SearchText())
		}
	}
}

func TestChosenLabelIsNeverPartOfAnAnswer(t *testing.T) {
	for _, options := range [][]int{{1, 9}, {0, 2}, nil} {
		call := reducedChoices(t, threeOptionRaise(), decisionEntry(t, "a", 2, DecisionKindAnswered, severalAnswer(options...)))
		if got := call.ChosenLabel(); got != "" {
			t.Fatalf("options %v: chosen label = %q, want none", options, got)
		}
	}
}

func TestLaterAnswersReplaceAllChosenOptions(t *testing.T) {
	several := decisionEntry(t, "a", 2, DecisionKindAnswered, severalAnswer(1, 3))
	one := decisionEntry(t, "b", 3, DecisionKindAnswered, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 2})
	if call := reducedChoices(t, threeOptionRaise(), several, one); call.ChosenOptions != nil || call.ChosenLabel() != "Browser" {
		t.Fatalf("after one option: chosen=%v label=%q", call.ChosenOptions, call.ChosenLabel())
	}
	dismissed := decisionEntry(t, "c", 3, DecisionKindDismissed, DecisionDismissedPayload{})
	if call := reducedChoices(t, threeOptionRaise(), several, dismissed); call.ChosenOptions != nil || call.Choice != "" {
		t.Fatalf("after dismiss: choice=%q chosen=%v", call.Choice, call.ChosenOptions)
	}
}

func TestSeveralOptionsNeverAgreeWithOnePredictedOption(t *testing.T) {
	raised := threeOptionRaise()
	raised.Prediction = &DecisionPrediction{Option: 1, Why: "Fast.", Undo: "Run it again."}
	call := reducedChoices(t, raised, decisionEntry(t, "a", 2, DecisionKindAnswered, severalAnswer(1, 3)))

	if agreed, known := call.PredictionAgreed(); agreed || !known {
		t.Fatalf("agreed=%t known=%t", agreed, known)
	}
}

// One-option answers are stored as before, so every older reader sees the same
// bytes.
func TestOneOptionAnswerIsStoredAsBefore(t *testing.T) {
	answer := NormalizeDecisionAnswer(severalAnswer(2, 2))
	answer.Note = "Tonight."
	raw, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"choice":"option","option":2,"note":"Tonight."}` {
		t.Fatalf("payload = %s", raw)
	}
	call := reducedChoices(t, threeOptionRaise(), decisionEntry(t, "a", 2, DecisionKindAnswered, answer))
	body, err := json.Marshal(call)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "chosenOptions") || strings.Contains(string(body), `"choose"`) {
		t.Fatalf("call = %s", body)
	}
}

func TestSeveralPicksAreStoredInTheOrderOfTheCall(t *testing.T) {
	picks := []int{3, 1, 3}
	got := NormalizeDecisionAnswer(severalAnswer(picks...))
	if want := severalAnswer(1, 3); !reflect.DeepEqual(got, want) {
		t.Fatalf("normalized = %+v", got)
	}
	if !slices.Equal(picks, []int{3, 1, 3}) {
		t.Fatalf("caller's picks were reordered: %v", picks)
	}
}

func TestValidateDecisionAnswerWithSeveralOptions(t *testing.T) {
	if err := ValidateDecisionAnswer(3, severalAnswer(1, 3)); err != nil {
		t.Fatalf("two of three: %v", err)
	}
	for name, test := range map[string]struct {
		answer DecisionAnsweredPayload
		rule   string
	}{
		"none":            {severalAnswer(), "several_invalid"},
		"not normalized":  {severalAnswer(3, 1), "several_invalid"},
		"repeated":        {severalAnswer(2, 2), "several_invalid"},
		"past the last":   {severalAnswer(1, 4), "option_range"},
		"before first":    {severalAnswer(0, 1), "option_range"},
		"with one option": {DecisionAnsweredPayload{Choice: DecisionChoiceSeveral, Option: 1, Options: []int{1, 2}}, "several_invalid"},
		"list on option":  {DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 1, Options: []int{1, 2}}, "several_invalid"},
		"list on other":   {DecisionAnsweredPayload{Choice: DecisionChoiceOther, Note: "n", Options: []int{1, 2}}, "several_invalid"},
	} {
		if rule := decisionRuleName(ValidateDecisionAnswer(3, test.answer)); rule != test.rule {
			t.Errorf("%s: rule = %q, want %q", name, rule, test.rule)
		}
	}
}

func decisionRuleName(err error) string {
	var broken *DecisionRuleError
	if errors.As(err, &broken) {
		return broken.Rule
	}
	return ""
}

func TestValidateDecisionRaiseChoose(t *testing.T) {
	for _, choose := range []string{"", DecisionChooseSeveral} {
		raised := threeOptionRaise()
		raised.Choose = choose
		if err := ValidateDecisionRaise(raised); err != nil {
			t.Fatalf("choose %q: %v", choose, err)
		}
	}
	for _, choose := range []string{"one", "any", "two"} {
		raised := threeOptionRaise()
		raised.Choose = choose
		if rule := decisionRuleName(ValidateDecisionRaise(raised)); rule != "choose_invalid" {
			t.Fatalf("choose %q: rule = %q", choose, rule)
		}
	}
	plan := threeOptionRaise()
	plan.Reference, plan.Choose = PlanFirstDecisionReference, DecisionChooseSeveral
	if rule := decisionRuleName(ValidateDecisionRaise(plan)); rule != "several_not_offered" {
		t.Fatalf("plan approval: rule = %q", rule)
	}
	team := threeOptionRaise()
	team.Reference, team.Options, team.Choose = GoalStaffingDecisionReference, team.Options[:2], DecisionChooseSeveral
	if rule := decisionRuleName(ValidateDecisionRaise(team)); rule != "several_not_offered" {
		t.Fatalf("team request: rule = %q", rule)
	}
}

func TestDecisionCallTakesSeveralOnlyWhenRaisedSo(t *testing.T) {
	several := DecisionRaisedPayload{Choose: DecisionChooseSeveral}
	for name, test := range map[string]struct {
		call DecisionCall
		want bool
	}{
		"raised to take several": {DecisionCall{Origin: "h_far", Raised: several}, true},
		"ordinary, raised here":  {DecisionCall{Origin: "h_here"}, false},
		"ordinary, from afar":    {DecisionCall{Origin: "h_far"}, false},
		"a later form":           {DecisionCall{Raised: DecisionRaisedPayload{Choose: "ranked"}}, false},
		"result review":          {DecisionCall{Raised: DecisionRaisedPayload{Result: &DecisionResult{}, Choose: DecisionChooseSeveral}}, false},
		"plan approval":          {DecisionCall{Raised: DecisionRaisedPayload{Reference: PlanFirstDecisionReference, Choose: DecisionChooseSeveral}}, false},
		"not a question":         {DecisionCall{Raised: several, Decided: &DecisionDecidedDetail{}}, false},
		"team request":           {DecisionCall{Raised: DecisionRaisedPayload{Reference: GoalStaffingDecisionReference, Options: make([]DecisionOption, 2), Choose: DecisionChooseSeveral}}, false},
	} {
		if got := test.call.TakesSeveral(); got != test.want {
			t.Errorf("%s: takes several = %t", name, got)
		}
	}
}

func TestDecisionCardHasCheckboxesOnlyWhenDrawnWithThem(t *testing.T) {
	for choose, want := range map[string]bool{DecisionChooseSeveral: true, "": false} {
		call := cardTestCall()
		call.Raised.Choose = choose
		raw, err := DecisionCardDetail(call)
		if err != nil {
			t.Fatal(err)
		}
		if got := DecisionCardHasCheckboxes(call.ID, raw); got != want {
			t.Errorf("choose %q: checkboxes = %t", choose, got)
		}
	}
}

// The phone already shows and answers a checkbox question, so a call raised for
// several options reaches it without a new app.
func TestDecisionCardForSeveralOptionsIsACheckboxQuestion(t *testing.T) {
	call := cardTestCall()
	call.Raised.Choose = DecisionChooseSeveral
	raw, err := DecisionCardDetail(call)
	if err != nil {
		t.Fatal(err)
	}
	questionField, _ := DecisionCardFields(call.ID)
	var detail struct {
		Schema struct {
			Properties map[string]struct {
				Type  string           `json:"type"`
				OneOf []map[string]any `json:"oneOf"`
				Items struct {
					Type  string           `json:"type"`
					AnyOf []map[string]any `json:"anyOf"`
				} `json:"items"`
			} `json:"properties"`
		} `json:"schema"`
	}
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatal(err)
	}
	question := detail.Schema.Properties[questionField]
	if question.Type != "array" || question.OneOf != nil || question.Items.Type != "string" || len(question.Items.AnyOf) != 2 {
		t.Fatalf("question = %+v", question)
	}
	if question.Items.AnyOf[0]["const"] != "1" || question.Items.AnyOf[0]["title"] != "Keep (recommended)" {
		t.Fatalf("first choice = %v", question.Items.AnyOf[0])
	}
}

func TestDecisionCardForAnOrdinaryCallIsUnchanged(t *testing.T) {
	before, err := DecisionCardDetail(cardTestCall())
	if err != nil {
		t.Fatal(err)
	}
	call := cardTestCall()
	call.Raised.Choose = "ranked" // a form this build does not know
	after, err := DecisionCardDetail(call)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("an unknown choose value changed the card: %s", after)
	}
}

func TestDecisionCardAnswerWithTickedOptions(t *testing.T) {
	questionField, customField := DecisionCardFields("dec_1")
	for name, test := range map[string]struct {
		content  map[string]any
		want     DecisionAnsweredPayload
		answered bool
	}{
		"two":           {map[string]any{questionField: []any{"3", "1"}, customField: "Both."}, DecisionAnsweredPayload{Choice: DecisionChoiceSeveral, Options: []int{1, 3}, Note: "Both."}, true},
		"one":           {map[string]any{questionField: []any{"2"}}, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 2}, true},
		"none and text": {map[string]any{questionField: []any{}, customField: "Neither."}, DecisionAnsweredPayload{Choice: DecisionChoiceOther, Note: "Neither."}, true},
		"skipped":       {map[string]any{questionField: []any{}}, DecisionAnsweredPayload{}, false},
	} {
		got, answered, err := DecisionCardAnswer("dec_1", test.content, true)
		if err != nil || answered != test.answered || !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: answer=%+v answered=%t err=%v", name, got, answered, err)
		}
	}
	for _, bad := range [][]any{{"1", 2.0}, {"1", "x"}, {"0"}} {
		if _, _, err := DecisionCardAnswer("dec_1", map[string]any{questionField: bad}, true); decisionRuleName(err) != "card_option_invalid" {
			t.Errorf("%v: err = %v", bad, err)
		}
	}
}
