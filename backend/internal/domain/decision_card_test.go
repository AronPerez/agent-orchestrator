package domain

import (
	"encoding/json"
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
	question := detail.Schema.Properties["question_0"]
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
	custom := detail.Schema.Properties["question_0_custom"]
	if custom.Type != "string" || custom.MaxLength != MaxDecisionNote || custom.Title == "" {
		t.Fatalf("something else = %+v", custom)
	}
}

func TestDecisionCardAnswerMapsTheForm(t *testing.T) {
	for _, tc := range []struct {
		name    string
		content map[string]any
		want    DecisionAnsweredPayload
	}{
		{"option", map[string]any{"question_0": "2"}, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 2}},
		{"something else", map[string]any{"question_0_custom": "  Revert only #22123  "}, DecisionAnsweredPayload{Choice: DecisionChoiceOther, Note: "Revert only #22123"}},
		{"option with a note", map[string]any{"question_0": "1", "question_0_custom": "and tell Andrew"}, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 1, Note: "and tell Andrew"}},
		{"blank text is no note", map[string]any{"question_0": "1", "question_0_custom": "   "}, DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecisionCardAnswer(tc.content)
			if err != nil || got != tc.want {
				t.Fatalf("answer = %+v err=%v, want %+v", got, err, tc.want)
			}
		})
	}
	for name, content := range map[string]map[string]any{
		"empty":         {},
		"blank":         {"question_0": "", "question_0_custom": " "},
		"not a number":  {"question_0": "Keep"},
		"zero":          {"question_0": "0"},
		"array":         {"question_0": []any{"1"}},
		"unknown field": {"question_0": "1", "question_7": "2"},
	} {
		if got, err := DecisionCardAnswer(content); err == nil {
			t.Fatalf("%s: answer = %+v, want an error", name, got)
		}
	}
}
