package domain

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// A decision card is a chat question the daemon writes, not an agent: one
// pending user_input activity in the asking session's conversation for each
// call in Needs you. The phone app in the App Store has no decision screen,
// but it already shows and answers this kind of question, so a call can be
// answered from the phone through it. The answer is an ordinary ledger answer;
// the agent never sees the card.

// DecisionCardRequestPrefix marks a decision card's request id. A request id
// with this prefix is answered by the ledger, never by an agent.
const DecisionCardRequestPrefix = "ao-decision:"

const (
	decisionCardQuestion = "question_0"
	decisionCardCustom   = "question_0_custom"
)

// DecisionCardRequestID is the request id of the card for one call.
func DecisionCardRequestID(callID string) string {
	return DecisionCardRequestPrefix + callID
}

// DecisionCardCallID returns the call a card's request id names.
func DecisionCardCallID(requestID string) (string, bool) {
	callID, ok := strings.CutPrefix(requestID, DecisionCardRequestPrefix)
	if !ok || callID == "" {
		return "", false
	}
	return callID, true
}

// IsDecisionCardRequest reports whether a request id names a decision card.
func IsDecisionCardRequest(requestID string) bool {
	_, ok := DecisionCardCallID(requestID)
	return ok
}

// DecisionCardDetail is the card's user_input detail: one question whose
// choices are the call's options (numbered from 1, the recommended one marked)
// and a free-text "something else". It uses the question_N / question_N_custom
// form that the phone's question card pages.
func DecisionCardDetail(call DecisionCall) (json.RawMessage, error) {
	choices := make([]any, 0, len(call.Raised.Options))
	for i, option := range call.Raised.Options {
		title := option.Label
		if option.Recommended {
			title += " (recommended)"
		}
		choice := map[string]any{"const": strconv.Itoa(i + 1), "title": title}
		if consequence := strings.TrimSpace(option.Consequence); consequence != "" {
			choice["description"] = consequence
		}
		choices = append(choices, choice)
	}
	question := strings.TrimSpace(call.Raised.Title)
	for _, part := range []string{call.Raised.Context, recommendWhy(call.Raised.RecommendWhy)} {
		if part = strings.TrimSpace(part); part != "" {
			question += "\n\n" + part
		}
	}
	return json.Marshal(map[string]any{
		"inputMode":      "form",
		"message":        "Decision needed: " + strings.TrimSpace(call.Raised.Title),
		"decisionCallId": call.ID,
		"schema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				decisionCardQuestion: map[string]any{
					"type": "string", "title": strings.TrimSpace(call.Raised.Title),
					"description": question, "oneOf": choices,
				},
				decisionCardCustom: map[string]any{
					"type": "string", "title": "Something else: say what to do", "maxLength": MaxDecisionNote,
				},
			},
		},
	})
}

func recommendWhy(why string) string {
	if why = strings.TrimSpace(why); why == "" {
		return ""
	}
	return "Recommended because: " + why
}

// DecisionCardAnswer maps a card's submitted form to an answer: a chosen
// option (with any typed text as its note), or "something else" with the
// typed text. Whether the option exists and the note is allowed is checked
// when the answer is recorded (ValidateDecisionAnswer).
func DecisionCardAnswer(content map[string]any) (DecisionAnsweredPayload, error) {
	for name := range content {
		if name != decisionCardQuestion && name != decisionCardCustom {
			return DecisionAnsweredPayload{}, decisionRule("card_field_unknown", fmt.Sprintf("The card has no field %q.", name))
		}
	}
	note := ""
	if raw, present := content[decisionCardCustom]; present {
		text, ok := raw.(string)
		if !ok {
			return DecisionAnsweredPayload{}, decisionRule("card_note_invalid", "The \"something else\" answer must be text.")
		}
		note = strings.TrimSpace(text)
	}
	choice := ""
	if raw, present := content[decisionCardQuestion]; present {
		text, ok := raw.(string)
		if !ok {
			return DecisionAnsweredPayload{}, decisionRule("card_option_invalid", "Choose one of the options.")
		}
		choice = strings.TrimSpace(text)
	}
	if choice == "" {
		if note == "" {
			return DecisionAnsweredPayload{}, decisionRule("card_empty", "Choose an option or say what to do.")
		}
		return DecisionAnsweredPayload{Choice: DecisionChoiceOther, Note: note}, nil
	}
	option, err := strconv.Atoi(choice)
	if err != nil || option < 1 {
		return DecisionAnsweredPayload{}, decisionRule("card_option_invalid", "Choose one of the options.")
	}
	return DecisionAnsweredPayload{Choice: DecisionChoiceOption, Option: option, Note: note}, nil
}

// DecisionCardRef names one decision card waiting for an answer.
type DecisionCardRef struct {
	ConversationID string
	RequestID      string
}
