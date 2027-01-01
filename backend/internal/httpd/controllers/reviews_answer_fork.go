package controllers

import (
	"fmt"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// reviewerStartAnswer is the answer when a reviewer could not start, or take a review,
// for a reason the person can act on, or nil. Restore and Switch give it too, so its
// words do not speak of a review. The technical cause is in the engine's log.
func reviewerStartAnswer(err error) *apierr.Error {
	if errors.Is(err, ports.ErrChatHostSilent) {
		return recoveryAnswer("The reviewer's process does not respond. Try again in a moment. If it keeps failing, restart the computer this session runs on, then try again.", err)
	}
	if errors.Is(err, ports.ErrChatRestartRequired) {
		return recoveryAnswer("Restart the computer this session runs on, then try again. The reviewer's agent did not shut down cleanly.", err)
	}
	// A reviewer's permission is fixed, so nobody can choose another one.
	if setting, value, refused := ports.RefusedChatSetting(err); refused && setting != "permission" {
		return apierr.Conflict("REVIEWER_SETTING_REFUSED", fmt.Sprintf(
			"The agent refused the %s setting \"%s\". Choose another one for the reviewer, then try again.", setting, value), nil)
	}
	return nil
}

// recoveryAnswer has the code a worker's Resume answers with. It keeps its cause for
// the error report that code gets; the person sees message alone.
func recoveryAnswer(message string, cause error) *apierr.Error {
	answer := apierr.Conflict("CHAT_RECOVERY_INCONCLUSIVE", message, nil)
	answer.Cause = cause
	return answer
}
