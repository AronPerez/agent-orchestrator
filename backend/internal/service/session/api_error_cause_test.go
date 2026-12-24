package session

import (
	"context"
	"errors"
	"testing"

	aoerrors "github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors/errorstest"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/observe/sentryobs"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

// AO-DAEMON-C5/CB/C9: the API error kept only its code, so Sentry showed the
// handler and never the failure that caused it.
func TestAPIErrorKeepsTheFailureAsItsCause(t *testing.T) {
	for _, tc := range []struct {
		sentinel error
		code     string
	}{
		{ports.ErrChatResumeFailed, "CHAT_RESUME_FAILED"},
		{ports.ErrChatDriverUnavailable, "CHAT_DRIVER_UNAVAILABLE"},
		{ports.ErrChatRecoveryInconclusive, "CHAT_RECOVERY_INCONCLUSIVE"},
	} {
		failure := aoerrors.Errorf("resume chat: %w", tc.sentinel)
		var mapped *apierr.Error
		if !errors.As(toAPIError(failure), &mapped) || mapped.Code != tc.code {
			t.Fatalf("toAPIError(%v) = %v, want code %s", failure, mapped, tc.code)
		}
		if mapped.Cause == nil || !errors.Is(mapped.Cause, tc.sentinel) {
			t.Fatalf("%s lost its cause: %v", tc.code, mapped.Cause)
		}
		errorstest.RequireOriginStack(t, mapped.Cause, "service/session")
	}
}

// A spawn stage error that no session mapping knows must still reach the
// spawn-specific mapping once mapped errors carry their cause.
func TestSpawnAPIErrorStillMapsUnknownStageErrors(t *testing.T) {
	var mapped *apierr.Error
	if !errors.As(toSpawnAPIError(aoerrors.Errorf("spawn: %w", errors.New("plain"))), &mapped) {
		t.Fatal("unmapped spawn error did not become an API error")
	}
	if !errors.As(toSpawnAPIError(aoerrors.Errorf("spawn: %w", ports.ErrChatResumeFailed)), &mapped) || mapped.Code != "CHAT_RESUME_FAILED" || mapped.Cause == nil {
		t.Fatalf("mapped spawn error = %v", mapped)
	}
}

// recordRestored maps the restore's API error again through actionErrorText;
// its retained cause must not be mapped a second time.
func TestAPIErrorIsNotMappedAgain(t *testing.T) {
	first := toAPIError(aoerrors.Errorf("resume chat: %w", ports.ErrChatRecoveryInconclusive))
	var once, twice *apierr.Error
	if !errors.As(first, &once) || !errors.As(toAPIError(first), &twice) || twice.Message != once.Message {
		t.Fatalf("second mapping changed the message: %q -> %q", once.Message, twice.Message)
	}
	if got := actionErrorText(first); got != once.Message {
		t.Fatalf("actionErrorText = %q, want %q", got, once.Message)
	}
}

// Restart, orchestrator archive and project removal all answer with this when
// the old agent does not stop, so it says what that means for the person.
func TestRefusedAgentStopHasItsOwnReadableError(t *testing.T) {
	failure := aoerrors.Errorf("retire replacement mer-1: controller stop unconfirmed: %w: %w: %w",
		sessionmanager.ErrAgentStopUnconfirmed, ports.ErrChatRecoveryInconclusive, context.DeadlineExceeded)
	var mapped *apierr.Error
	if !errors.As(toAPIError(failure), &mapped) || mapped.Kind != apierr.KindConflict || mapped.Code != "AGENT_STOP_UNCONFIRMED" {
		t.Fatalf("toAPIError = %v, want conflict AGENT_STOP_UNCONFIRMED", mapped)
	}
	const want = "The session's agent could not be stopped, so this action was not completed. Waiting messages were kept; try again in a moment."
	if mapped.Message != want {
		t.Fatalf("message = %q, want %q", mapped.Message, want)
	}
	if mapped.Cause == nil || !errors.Is(mapped.Cause, sessionmanager.ErrAgentStopUnconfirmed) {
		t.Fatalf("lost its cause: %v", mapped.Cause)
	}
	if !sentryobs.IsFaultCode(mapped.Code) {
		t.Fatalf("%s is not reported as a daemon fault", mapped.Code)
	}
}

func TestRefusedWorkerArchiveSaysWhatToDo(t *testing.T) {
	worker := aoerrors.Errorf("kill mer-1: controller stop unconfirmed: %w: %w: %w",
		sessionmanager.ErrWorkerStopUnconfirmed, ports.ErrChatRecoveryInconclusive, context.DeadlineExceeded)
	const workers = "The agent could not be stopped, so the session was not archived. Try again in a moment. If it keeps failing, restart this computer, then archive it."
	for _, tc := range []struct {
		name    string
		failure error
		want    string
	}{
		{"worker", worker, workers},
		// An orchestrator refused by one of its subagents keeps its own sentence.
		{"orchestrator", aoerrors.Errorf("%w: %w", sessionmanager.ErrAgentStopUnconfirmed, worker),
			"The session's agent could not be stopped, so this action was not completed. Waiting messages were kept; try again in a moment."},
	} {
		var mapped *apierr.Error
		if !errors.As(toAPIError(tc.failure), &mapped) || mapped.Kind != apierr.KindConflict || mapped.Code != "AGENT_STOP_UNCONFIRMED" {
			t.Fatalf("%s: toAPIError = %v, want conflict AGENT_STOP_UNCONFIRMED", tc.name, mapped)
		}
		if mapped.Message != tc.want {
			t.Errorf("%s: message = %q, want %q", tc.name, mapped.Message, tc.want)
		}
	}
}
