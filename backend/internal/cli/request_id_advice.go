package cli

import (
	"errors"
	"fmt"
	"net"
)

// replyLost reports whether the daemon may have taken a request that failed
// with err: nothing answered it, and it is not known to be unsent.
func replyLost(err error) bool {
	var op *net.OpError
	var preflight remotePreflightError
	return err != nil && !errors.As(err, new(apiResponseError)) && !errors.As(err, &preflight) &&
		!errors.Is(err, errDaemonNotRunning) && !errors.Is(err, errNotDelivered) &&
		(!errors.As(err, &op) || op.Op != "dial")
}

// repeatAdvice says how to repeat a start whose reply was lost, where check is
// the command that shows whether it started. Releases up to v0.13.3 accept a
// spawn and ignore its request id, so on another computer the check comes first.
func (c *commandContext) repeatAdvice(requestID, check, outcome string) string {
	again := "run the same command again with `--request-id " + shellQuote(requestID) + "`"
	if c.remote != nil || (c.host != "" && !c.onCloud()) {
		return fmt.Sprintf("check %s%s first, because an older version there may ignore the id; if it is not there, %s", check, c.resolvedBySuffix(), again)
	}
	return again + ": " + outcome
}

// sessionListCheck is the command that shows whether a session was started,
// including one that has already ended.
func sessionListCheck(project string, orchestrator bool) string {
	command := "ao session ls"
	if project != "" {
		command += " --project " + project
	}
	if orchestrator {
		command += " --all"
	}
	return "`" + command + " --include-terminated`"
}

// requestIDConflict words the refusal of a request id that already belongs to
// other work in terms of --request-id. The code and daemon request id stay.
func requestIDConflict(err error, requestID, outcome string) error {
	var apiErr apiResponseError
	if requestID == "" || !errors.As(err, &apiErr) {
		return err
	}
	owner := "a different task"
	switch apiErr.ErrorBody.Code {
	case "CHAT_MESSAGE_IDEMPOTENCY_CONFLICT", "CLIENT_REQUEST_CONFLICT", "IDEMPOTENCY_CONFLICT":
	case "BACKLOG_REQUEST_CONFLICT":
		if id, _ := apiErr.ErrorBody.Details["taskId"].(string); id != "" {
			owner = "backlog task " + id
		}
	default:
		return err
	}
	apiErr.ErrorBody.Message = fmt.Sprintf("--request-id %s already belongs to %s, %s; use a new id, or repeat the first command unchanged", shellQuote(requestID), owner, outcome)
	return apiErr
}
