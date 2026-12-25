package domain

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func cardTestCall() DecisionCall {
	return DecisionCall{
		ID: "dec_1", Origin: "h_here", State: DecisionStateNeedsYou,
		Raised: DecisionRaisedPayload{
			Title:   "Keep or revert the merge?",
			Context: "Two held PRs merged under your login.",
			Options: []DecisionOption{
				{Label: "Keep", Consequence: "Leave both merged.", Recommended: true},
				{Label: "Revert", Consequence: "Open revert PRs."},
			},
			RecommendWhy: "Both passed review.",
		},
	}
}

func TestDecisionCardRequestIDRoundTrips(t *testing.T) {
	id := DecisionCardRequestID("dec_1")
	if id != "ao-decision:dec_1" {
		t.Fatalf("request id = %q", id)
	}
	if call, ok := DecisionCardCallID(id); !ok || call != "dec_1" {
		t.Fatalf("call id = %q ok=%v", call, ok)
	}
	for _, other := range []string{"", "req-1", "ao-decision:", "ao-decisionx:dec_1", "AO-DECISION:dec_1"} {
		if call, ok := DecisionCardCallID(other); ok {
			t.Fatalf("%q parsed as a card for %q", other, call)
		}
	}
}

// The phone pages exactly the question_N / question_N_custom form that the
// chat question card already answers (see the ACP question mapping).
func TestDecisionCardDetailIsTheFormThePhoneAnswers(t *testing.T) {
	raw, err := DecisionCardDetail(cardTestCall())
	if err != nil {
		t.Fatalf("detail: %v", err)
	}
	var detail struct {
		InputMode string `json:"inputMode"`
		Message   string `json:"message"`
		CallID    string `json:"decisionCallId"`
		Schema    struct {
			Type       string `json:"type"`
			Properties map[string]struct {
				Type        string `json:"type"`
				Title       string `json:"title"`
				Description string `json:"description"`
				MaxLength   int    `json:"maxLength"`
				OneOf       []struct {
					Const       string `json:"const"`
					Title       string `json:"title"`
					Description string `json:"description"`
				} `json:"oneOf"`
			} `json:"properties"`
		} `json:"schema"`
	}
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if detail.InputMode != "form" || detail.CallID != "dec_1" || detail.Schema.Type != "object" || len(detail.Schema.Properties) != 2 {
		t.Fatalf("detail = %+v", detail)
	}
	if !strings.Contains(detail.Message, "Keep or revert the merge?") {
		t.Fatalf("message = %q", detail.Message)
	}
	questionField, customField := DecisionCardFields("dec_1")
	question := detail.Schema.Properties[questionField]
	if question.Type != "string" || !strings.HasPrefix(question.Description, "Keep or revert the merge?") ||
		!strings.Contains(question.Description, "Two held PRs merged under your login.") ||
		!strings.Contains(question.Description, "Both passed review.") {
		t.Fatalf("question = %+v", question)
	}
	if len(question.OneOf) != 2 ||
		question.OneOf[0].Const != "1" || question.OneOf[0].Title != "Keep (recommended)" || question.OneOf[0].Description != "Leave both merged." ||
		question.OneOf[1].Const != "2" || question.OneOf[1].Title != "Revert" || question.OneOf[1].Description != "Open revert PRs." {
		t.Fatalf("options = %+v", question.OneOf)
	}
	custom := detail.Schema.Properties[customField]
	if custom.Type != "string" || custom.MaxLength != MaxDecisionNote || custom.Title == "" {
		t.Fatalf("something else = %+v", custom)
	}
}

// Each card's fields are its own. The phone keeps one card mounted while the
// next call's card replaces the last, so its form state can still hold the
// previous card's answer; a shared field name would carry that answer over.
func TestDecisionCardFieldsAreUniquePerCall(t *testing.T) {
	q1, c1 := DecisionCardFields("dec_1")
	q2, c2 := DecisionCardFields("dec_2")
	if q1 == q2 || c1 == c2 || c1 != q1+"_custom" || c2 != q2+"_custom" {
		t.Fatalf("fields = %s/%s and %s/%s", q1, c1, q2, c2)
	}
	if again, _ := DecisionCardFields("dec_1"); again != q1 {
		t.Fatalf("fields are not stable: %s then %s", q1, again)
	}
	// The phone pages only question_<n> / question_<n>_custom.
	for _, name := range []string{q1, c1, q2, c2} {
		if !strings.HasPrefix(name, "question_") {
			t.Fatalf("field %q is not in the question_<n> form", name)
		}
	}
}

func TestDecisionCardAnswerMapsTheForm(t *testing.T) {
	q, c := DecisionCardFields("dec_1")
	for _, tc := range []struct {
		name    string
		content map[string]any
		want    DecisionAnsweredPayload
	}{
		{"option", map[string]any{q: "2"}, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 2}},
		{"something else", map[string]any{c: "  Revert only #22123  "}, DecisionAnsweredPayload{Choice: DecisionChoiceOther, Note: "Revert only #22123"}},
		{"option with a note", map[string]any{q: "1", c: "and tell Andrew"}, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 1, Note: "and tell Andrew"}},
		{"blank text is no note", map[string]any{q: "1", c: "   "}, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 1}},
		{"another card's leftover answer is ignored", map[string]any{"question_0": "1", c: "Revert"}, DecisionAnsweredPayload{Choice: DecisionChoiceOther, Note: "Revert"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, answered, err := DecisionCardAnswer("dec_1", tc.content, false)
			if err != nil || !answered || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("answer = %+v answered=%v err=%v, want %+v", got, answered, err, tc.want)
			}
		})
	}
	// Nothing of this card's own (Skip, or only a previous card's leftovers):
	// no answer, and no error.
	other, _ := DecisionCardFields("dec_other")
	for name, content := range map[string]map[string]any{
		"empty":                  {},
		"blank":                  {q: "", c: " "},
		"only another card's":    {other: "1"},
		"only an agent question": {"question_0": "1", "question_0_custom": "x"},
	} {
		if got, answered, err := DecisionCardAnswer("dec_1", content, false); err != nil || answered {
			t.Fatalf("%s: answer = %+v answered=%v err=%v, want no answer", name, got, answered, err)
		}
	}
	for name, content := range map[string]map[string]any{
		"not a number":  {q: "Keep"},
		"zero":          {q: "0"},
		"array":         {q: []any{"1"}},
		"note not text": {c: 7},
	} {
		if got, _, err := DecisionCardAnswer("dec_1", content, false); err == nil {
			t.Fatalf("%s: answer = %+v, want an error", name, got)
		}
	}
}

func TestResultDecisionCardHasNoEmptyDescriptionOrRecommendation(t *testing.T) {
	call := cardTestCall()
	call.Raised.Result = &DecisionResult{SessionID: "worker", SessionName: "Worker", ReportID: "rpt_test", WorkspaceRevision: "v1"}
	call.Raised.RecommendWhy = ""
	call.Raised.Options = []DecisionOption{{Label: "Accept result", Consequence: "Accepting this result won't merge it."}, {Label: "Request changes"}}
	raw, err := DecisionCardDetail(call)
	if err != nil {
		t.Fatal(err)
	}
	var detail struct {
		Schema struct {
			Properties map[string]struct {
				OneOf []map[string]any `json:"oneOf"`
			} `json:"properties"`
		} `json:"schema"`
	}
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatal(err)
	}
	field, _ := DecisionCardFields(call.ID)
	options := detail.Schema.Properties[field].OneOf
	if len(options) != 2 || options[0]["title"] != "Accept result" || options[1]["title"] != "Request changes" || options[1]["description"] != nil || strings.Contains(string(raw), "recommended") {
		t.Fatalf("detail=%s", raw)
	}
}

func TestDecisionCardReviewedHead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result *DecisionResult
		line   string
	}{
		{"passed", &DecisionResult{WorkspaceRevision: "rev", Repositories: []WorkspaceRepositoryCommit{{Name: "__root__", Commit: "3f9c2ab123456789"}}, VerificationState: ReportVerificationPassed}, "Reviewed head: 3f9c2ab · Verified"},
		{"no check", &DecisionResult{WorkspaceRevision: "rev", Repositories: []WorkspaceRepositoryCommit{{Name: "__root__", Commit: "3f9c2ab123456789"}}}, "Reviewed head: 3f9c2ab"},
		{"multiple", &DecisionResult{WorkspaceRevision: "rev", Repositories: []WorkspaceRepositoryCommit{{Name: "__root__", Commit: "3f9c2ab123456789"}, {Name: "library", Commit: "9a1b2c3123456789"}}, VerificationState: ReportVerificationPassed}, "Reviewed head: Main repository 3f9c2ab, library 9a1b2c3 · Verified"},
		{"unknown", &DecisionResult{WorkspaceRevision: "rev"}, "Reviewed head: Unknown"},
		{"no result", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := cardTestCall()
			call.Raised.Result = tc.result
			raw, err := DecisionCardDetail(call)
			if err != nil {
				t.Fatal(err)
			}
			var detail struct {
				WorkspaceRevision string `json:"workspaceRevision"`
				Schema            struct {
					Properties map[string]struct {
						Description string `json:"description"`
					} `json:"properties"`
				} `json:"schema"`
			}
			if err := json.Unmarshal(raw, &detail); err != nil {
				t.Fatal(err)
			}
			q, _ := DecisionCardFields(call.ID)
			want := call.Raised.Title + "\n\n" + call.Raised.Context
			if tc.line != "" {
				want += "\n\n" + tc.line
			}
			want += "\n\nRecommended because: " + call.Raised.RecommendWhy
			if got := detail.Schema.Properties[q].Description; got != want {
				t.Fatalf("description = %q, want %q", got, want)
			}
			if tc.result != nil && detail.WorkspaceRevision != tc.result.WorkspaceRevision {
				t.Fatalf("revision = %q", detail.WorkspaceRevision)
			}
			if tc.result == nil && strings.Contains(string(raw), "workspaceRevision") {
				t.Fatalf("unexpected revision: %s", raw)
			}
		})
	}
}
