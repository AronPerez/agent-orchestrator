package session

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

func TestRestartAdviceIsShownOnlyWhenARestartUnblocks(t *testing.T) {
	const advice = "Restart this computer, then try again. This session's agent did not shut down cleanly."
	// The same host error, as a stop or archive would return it.
	blocked := fmt.Errorf("%w: persistent ACP host: %w", ports.ErrChatRecoveryInconclusive,
		&persistenthost.RestartRequiredError{Err: errors.New("admitted chat host 41 exited")})
	relaunch := fmt.Errorf("resume chat: %w: %w", sessionmanager.ErrRestartRequired, blocked)
	stopped := fmt.Errorf("exit agent: %w: the agent of a stopped session may still run", sessionmanager.ErrRestartRequired)
	refusedArchive := fmt.Errorf("controller stop unconfirmed: %w: %w",
		sessionmanager.ErrWorkerStopUnconfirmed, relaunch)

	restore := func(s *Service) error { _, err := s.Restore(context.Background(), "mer-1"); return err }
	resume := func(s *Service) error { _, err := s.ResumeAgent(context.Background(), "mer-1"); return err }
	exit := func(s *Service) error { _, err := s.ExitAgent(context.Background(), "mer-1"); return err }
	archive := func(s *Service) error { _, err := s.Kill(context.Background(), "mer-1"); return err }

	for _, tc := range []struct {
		name string
		do   func(*Service) error
		err  error
		code string
		// prefix is the start of today's message, when advice is not wanted.
		prefix string
	}{
		{"restore", restore, relaunch, "CHAT_RECOVERY_INCONCLUSIVE", ""},
		{"resume", resume, relaunch, "CHAT_RECOVERY_INCONCLUSIVE", ""},
		{"restore of another block", restore, blocked, "CHAT_RECOVERY_INCONCLUSIVE", "Orchestrator could not safely reconnect"},
		{"agent exit", exit, blocked, "CHAT_RECOVERY_INCONCLUSIVE", "Orchestrator could not safely reconnect"},
		{"agent exit of a waiting chat", exit, errors.Join(sessionmanager.ErrRestartRequired, blocked), "CHAT_RECOVERY_INCONCLUSIVE", ""},
		{"agent exit of a stopped chat", exit, stopped, "CHAT_RECOVERY_INCONCLUSIVE", ""},
		{"archive", archive, blocked, "CHAT_RECOVERY_INCONCLUSIVE", "Orchestrator could not safely reconnect"},
		{"refused archive", archive, refusedArchive, "AGENT_STOP_UNCONFIRMED", "The agent could not be stopped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &Service{manager: &fakeCommander{restoreErr: tc.err, killErr: tc.err}, store: newFakeStore()}
			err := tc.do(svc)
			var api *apierr.Error
			if !errors.As(err, &api) || api.Kind != apierr.KindConflict || api.Code != tc.code {
				t.Fatalf("error = %v, want conflict %s", err, tc.code)
			}
			if tc.prefix == "" {
				if api.Message != advice {
					t.Fatalf("message = %q, want %q", api.Message, advice)
				}
			} else if !strings.HasPrefix(api.Message, tc.prefix) {
				t.Fatalf("message = %q, want today's %q", api.Message, tc.prefix)
			}
		})
	}
}
