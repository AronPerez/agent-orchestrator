package domain

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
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

// DecisionCardFields names a card's two form fields: its options and its
// "something else" text. They are unique to the call. The phone keeps one
// question card mounted while the next call's card replaces the last, without
// clearing its form state, so with shared names an answer (or Skip) on one
// card would carry the previous card's choice. The phone pages only the
// question_<n> / question_<n>_custom form, so n is derived from the call id.
func DecisionCardFields(callID string) (question, custom string) {
	h := fnv.New32a()
	_, _ = h.Write([]byte(callID))
	question = fmt.Sprintf("question_%d", h.Sum32())
	return question, question + "_custom"
}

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
	questionField, customField := DecisionCardFields(call.ID)
	answer := map[string]any{"type": "string", "oneOf": choices}
	if call.Raised.Choose == DecisionChooseSeveral {
		answer = map[string]any{"type": "array", "items": map[string]any{"type": "string", "anyOf": choices}}
	}
	question := strings.TrimSpace(call.Raised.Title)
	reviewed := ""
	if result := call.Raised.Result; result != nil {
		commits := make([]string, 0, len(result.Repositories))
		for _, repo := range result.Repositories {
			commit := repo.Commit
			if len(commit) > 7 {
				commit = commit[:7]
			}
			if len(result.Repositories) > 1 {
				name := repo.Name
				if name == "__root__" {
					name = "Main repository"
				}
				commit = name + " " + commit
			}
			commits = append(commits, commit)
		}
		head := strings.Join(commits, ", ")
		if head == "" {
			head = "Unknown"
		}
		reviewed = "Reviewed head: " + head
		if result.VerificationState == ReportVerificationPassed {
			reviewed += " · Verified"
		}
	}
	for _, part := range []string{call.Raised.Context, reviewed, recommendWhy(call.Raised.RecommendWhy)} {
		if part = strings.TrimSpace(part); part != "" {
			question += "\n\n" + part
		}
	}
	answer["title"], answer["description"] = strings.TrimSpace(call.Raised.Title), question
	detail := map[string]any{
		"inputMode":      "form",
		"message":        "Decision needed: " + strings.TrimSpace(call.Raised.Title),
		"decisionCallId": call.ID,
		"schema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				questionField: answer,
				customField: map[string]any{
					"type": "string", "title": "Something else: say what to do", "maxLength": MaxDecisionNote,
				},
			},
		},
	}
	if call.Raised.Result != nil {
		detail["workspaceRevision"] = call.Raised.Result.WorkspaceRevision
	}
	return json.Marshal(detail)
}

func recommendWhy(why string) string {
	if why = strings.TrimSpace(why); why == "" {
		return ""
	}
	return "Recommended because: " + why
}

// DecisionCardAnswer maps a card's submitted form to an answer: a chosen
// option or ticked options (with any typed text as their note), or "something
// else" with the typed text. Only this call's own fields count; anything else
// in the form (left over from another card) is ignored. answered is false when
// the form holds nothing of this card's: the person skipped it. Whether the
// option exists and the note is allowed is checked when the answer is recorded
// (ValidateDecisionAnswer). checkboxes says the card was drawn with checkboxes:
// only such a card may send a list.
func DecisionCardAnswer(callID string, content map[string]any, checkboxes bool) (answer DecisionAnsweredPayload, answered bool, err error) {
	questionField, customField := DecisionCardFields(callID)
	note := ""
	if raw, present := content[customField]; present {
		text, ok := raw.(string)
		if !ok {
			return DecisionAnsweredPayload{}, false, decisionRule("card_note_invalid", "The \"something else\" answer must be text.")
		}
		note = strings.TrimSpace(text)
	}
	var picks []any
	if raw, present := content[questionField]; present {
		text, isText := raw.(string)
		list, isList := raw.([]any)
		switch {
		case isList && checkboxes:
			picks = list
		case !isText:
			return DecisionAnsweredPayload{}, false, decisionRule("card_option_invalid", "Choose one of the options.")
		case strings.TrimSpace(text) != "":
			picks = []any{text}
		}
	}
	options := make([]int, len(picks))
	for i, raw := range picks {
		text, _ := raw.(string)
		option, err := strconv.Atoi(strings.TrimSpace(text))
		if err != nil || option < 1 {
			return DecisionAnsweredPayload{}, false, decisionRule("card_option_invalid", "Choose one of the options.")
		}
		options[i] = option
	}
	if len(options) == 0 {
		if note == "" {
			return DecisionAnsweredPayload{}, false, nil
		}
		return DecisionAnsweredPayload{Choice: DecisionChoiceOther, Note: note}, true, nil
	}
	return NormalizeDecisionAnswer(DecisionAnsweredPayload{Choice: DecisionChoiceSeveral, Options: options, Note: note}), true, nil
}

// DecisionCardHasCheckboxes reports whether a card's stored detail asks its
// question with checkboxes.
func DecisionCardHasCheckboxes(callID string, detail json.RawMessage) bool {
	var card struct {
		Schema struct {
			Properties map[string]struct {
				Type string `json:"type"`
			} `json:"properties"`
		} `json:"schema"`
	}
	question, _ := DecisionCardFields(callID)
	return json.Unmarshal(detail, &card) == nil && card.Schema.Properties[question].Type == "array"
}

// DecisionCardRef names one decision card waiting for an answer.
type DecisionCardRef struct {
	ConversationID string
	RequestID      string
}
