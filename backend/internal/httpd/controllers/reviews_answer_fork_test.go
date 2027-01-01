package controllers_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

const secretDetail = "host 4711 at /srv/folder: Invalid params"

func TestReviewsTriggerNamesTheSettingTheAgentRefused(t *testing.T) {
	technical := errors.New(secretDetail)
	for name, tc := range map[string]struct {
		refusal error
		want    string
	}{
		"model at a start":                      {&ports.ChatStartRefusedError{Setting: "model", Value: "Sample", Cause: technical}, `The agent refused the model setting "Sample". Choose another one for the reviewer, then request the review again.`},
		"effort at a start":                     {&ports.ChatStartRefusedError{Setting: "effort", Value: "High", Cause: technical}, `The agent refused the effort setting "High". Choose another one for the reviewer, then request the review again.`},
		"model with a message, and no way back": {errors.Join(&ports.ChatSettingRefusedError{Setting: "model", Value: "Sample", Cause: technical}, errors.New("put the old model back: "+secretDetail)), `The agent refused the model setting "Sample". Choose another one for the reviewer, then request the review again.`},
		"model with a message":                  {&ports.ChatSettingRefusedError{Setting: "model", Value: "Sample", Cause: technical}, `The agent refused the model setting "Sample". Choose another one for the reviewer, then request the review again.`},
	} {
		t.Run(name, func(t *testing.T) {
			wantReviewAnswer(t, fmt.Errorf("launch reviewer: %w", tc.refusal), http.StatusConflict, "REVIEWER_SETTING_REFUSED", tc.want)
		})
	}
}

// Nobody can choose a reviewer's permission, so its refusal gives no advice.
func TestReviewsTriggerLeavesARefusedPermissionInternal(t *testing.T) {
	wantReviewAnswer(t, &ports.ChatStartRefusedError{Setting: "permission", Value: "Auto-approve", Cause: errors.New(secretDetail)},
		http.StatusInternalServerError, "REVIEW_OPERATION_FAILED", "Review operation failed")
}

func TestReviewsTriggerNamesAReviewerThatCannotBeReached(t *testing.T) {
	technical := errors.New(secretDetail)
	unknown := fmt.Errorf("%w: %w", ports.ErrChatRecoveryInconclusive, technical)
	for name, tc := range map[string]struct {
		err           error
		status        int
		code, message string
	}{
		"its process does not answer": {fmt.Errorf("launch reviewer: %w: %w", unknown, ports.ErrChatHostSilent), http.StatusConflict, "CHAT_RECOVERY_INCONCLUSIVE", "The reviewer's process does not respond, so the review was not started. Try again in a moment. If it keeps failing, restart the computer this session runs on, then request the review again."},
		"only a restart helps":        {fmt.Errorf("launch reviewer: %w: %w", unknown, ports.ErrChatRestartRequired), http.StatusConflict, "CHAT_RECOVERY_INCONCLUSIVE", "Restart the computer this session runs on, then request the review again. The reviewer's agent did not shut down cleanly."},
		"another cause":               {fmt.Errorf("launch reviewer: %w", unknown), http.StatusInternalServerError, "REVIEW_OPERATION_FAILED", "Review operation failed"},
	} {
		t.Run(name, func(t *testing.T) { wantReviewAnswer(t, tc.err, tc.status, tc.code, tc.message) })
	}
}

func TestReviewsTriggerPutsSignInFirst(t *testing.T) {
	signIn := "Sign in once, then retry the review."
	refused := &ports.ChatStartRefusedError{Setting: "model", Value: "Sample", Cause: errors.New(secretDetail)}
	for name, chain := range map[string]error{
		"sign-in outside": fmt.Errorf("%w: %w", &ports.ReviewerAuthRequiredError{Guidance: signIn}, refused),
		"sign-in inside":  &ports.ChatStartRefusedError{Setting: "model", Value: "Sample", Cause: &ports.ReviewerAuthRequiredError{Guidance: signIn}},
		"and no answer":   errors.Join(ports.ErrChatHostSilent, &ports.ReviewerAuthRequiredError{Guidance: signIn}),
		"and a restart":   errors.Join(ports.ErrChatRestartRequired, &ports.ReviewerAuthRequiredError{Guidance: signIn}),
	} {
		t.Run(name, func(t *testing.T) {
			wantReviewAnswer(t, chain, http.StatusConflict, "REVIEWER_AUTH_REQUIRED", signIn)
		})
	}
}

// wantReviewAnswer requests a review that fails with err.
func wantReviewAnswer(t *testing.T, err error, status int, code, message string) {
	t.Helper()
	body, got, headers := doRequest(t, newReviewTestServer(t, &fakeReviewService{triggerErr: err}), "POST", "/api/v1/sessions/mer-1/reviews/trigger", "")
	assertJSON(t, headers)
	assertErrorCode(t, body, got, status, code)
	var answer errorBody
	mustJSON(t, body, &answer)
	if answer.Message != message {
		t.Errorf("message = %q, want %q", answer.Message, message)
	}
	if strings.Contains(string(body), secretDetail) {
		t.Errorf("the answer carries the technical cause: %s", body)
	}
}
