package controllers_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	reviewcore "github.com/aoagents/agent-orchestrator/backend/internal/review"
)

const secretDetail = "host 4711 at /srv/folder: Invalid params"

func TestReviewerAnswerNamesTheSettingTheAgentRefused(t *testing.T) {
	technical := errors.New(secretDetail)
	for name, tc := range map[string]struct {
		refusal error
		want    string
	}{
		"model at a start":                      {&ports.ChatStartRefusedError{Setting: "model", Value: "Sample", Cause: technical}, `The agent refused the model setting "Sample". Choose another one for the reviewer, then try again.`},
		"effort at a start":                     {&ports.ChatStartRefusedError{Setting: "effort", Value: "High", Cause: technical}, `The agent refused the effort setting "High". Choose another one for the reviewer, then try again.`},
		"model with a message, and no way back": {errors.Join(&ports.ChatSettingRefusedError{Setting: "model", Value: "Sample", Cause: technical}, errors.New("put the old model back: "+secretDetail)), `The agent refused the model setting "Sample". Choose another one for the reviewer, then try again.`},
		"model with a message":                  {&ports.ChatSettingRefusedError{Setting: "model", Value: "Sample", Cause: technical}, `The agent refused the model setting "Sample". Choose another one for the reviewer, then try again.`},
	} {
		t.Run(name, func(t *testing.T) {
			wantReviewAnswer(t, fmt.Errorf("launch reviewer: %w", tc.refusal), http.StatusConflict, "REVIEWER_SETTING_REFUSED", tc.want)
		})
	}
}

// Nobody can choose a reviewer's permission, so its refusal gives no advice.
func TestReviewerAnswerLeavesARefusedPermissionInternal(t *testing.T) {
	wantReviewAnswer(t, &ports.ChatStartRefusedError{Setting: "permission", Value: "Auto-approve", Cause: errors.New(secretDetail)},
		http.StatusInternalServerError, "REVIEW_OPERATION_FAILED", "Review operation failed")
}

func TestReviewerAnswerNamesAReviewerThatCannotBeReached(t *testing.T) {
	technical := errors.New(secretDetail)
	unknown := fmt.Errorf("%w: %w", ports.ErrChatRecoveryInconclusive, technical)
	for name, tc := range map[string]struct {
		err           error
		status        int
		code, message string
	}{
		"its process does not answer": {fmt.Errorf("launch reviewer: %w: %w", unknown, ports.ErrChatHostSilent), http.StatusConflict, "CHAT_RECOVERY_INCONCLUSIVE", "The reviewer's process does not respond. Try again in a moment. If it keeps failing, restart the computer this session runs on, then try again."},
		"only a restart helps":        {fmt.Errorf("launch reviewer: %w: %w", unknown, ports.ErrChatRestartRequired), http.StatusConflict, "CHAT_RECOVERY_INCONCLUSIVE", "Restart the computer this session runs on, then try again. The reviewer's agent did not shut down cleanly."},
		"another cause":               {fmt.Errorf("launch reviewer: %w", unknown), http.StatusInternalServerError, "REVIEW_OPERATION_FAILED", "Review operation failed"},
	} {
		t.Run(name, func(t *testing.T) { wantReviewAnswer(t, tc.err, tc.status, tc.code, tc.message) })
	}
}

func TestReviewerAnswerPutsSignInFirst(t *testing.T) {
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

// Claude's own check before a start reports a missing sign-in with its own error.
func TestReviewerAnswerKnowsBothSignInErrors(t *testing.T) {
	technical := errors.New(secretDetail)
	for name, err := range map[string]error{
		"the chat's":                  fmt.Errorf("launch reviewer: %w: %w", ports.ErrChatAuthRequired, technical),
		"the agent's":                 fmt.Errorf("launch reviewer: %w: %w", ports.ErrAgentAuthRequired, technical),
		"the agent's, model refused":  errors.Join(&ports.ChatStartRefusedError{Setting: "model", Value: "Sample", Cause: technical}, ports.ErrAgentAuthRequired),
		"the agent's, and no process": errors.Join(ports.ErrChatHostSilent, ports.ErrAgentAuthRequired),
	} {
		t.Run(name, func(t *testing.T) {
			wantReviewAnswer(t, err, http.StatusConflict, "REVIEWER_AUTH_REQUIRED", "The reviewer agent is installed but not authenticated")
		})
	}
}

// failingReviewer fails whatever starts a reviewer.
type failingReviewer struct {
	*fakeReviewService
	err error
}

func (f failingReviewer) RestoreReviewer(context.Context, domain.SessionID) error { return f.err }

func (f failingReviewer) SwitchReviewer(context.Context, domain.SessionID, domain.ReviewerHarness, domain.AgentConfig) (reviewcore.SessionReviews, error) {
	return reviewcore.SessionReviews{}, f.err
}

// wantReviewAnswer has a review, a Restore and a Switch fail with err. Nobody asked
// for a review with the last two, so no answer may speak of one.
func wantReviewAnswer(t *testing.T, err error, status int, code, message string) {
	t.Helper()
	srv := newReviewTestServer(t, failingReviewer{&fakeReviewService{triggerErr: err}, err})
	for _, action := range []string{"trigger", "restore", "switch"} {
		body, got, headers := doRequest(t, srv, "POST", "/api/v1/sessions/mer-1/reviews/"+action, `{"harness":"claude-code"}`)
		assertJSON(t, headers)
		assertErrorCode(t, body, got, status, code)
		var answer errorBody
		mustJSON(t, body, &answer)
		if answer.Message != message {
			t.Errorf("%s: message = %q, want %q", action, answer.Message, message)
		}
		if strings.Contains(string(body), secretDetail) {
			t.Errorf("%s: the answer carries the technical cause: %s", action, body)
		}
	}
}
