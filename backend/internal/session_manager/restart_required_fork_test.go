package sessionmanager

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func TestRestoreAndResumeMarkABlockOnlyARestartClears(t *testing.T) {
	blocked := func(cause error) error {
		return fmt.Errorf("%w: persistent ACP host: %w", ports.ErrChatRecoveryInconclusive, cause)
	}
	detail := errors.New("admitted chat host 41 exited on the current boot without proving provider-tree cleanup")
	unclean := blocked(&persistenthost.RestartRequiredError{Err: detail})

	for _, tc := range []struct {
		name     string
		startErr error
		env      map[string]string
		want     bool
	}{
		{"unclean exit", unclean, nil, true},
		// Redaction replaces the error, and its chain with it.
		{"unclean exit with a redacted value", unclean, map[string]string{"REPLICAS": "41"}, true},
		{"another block", blocked(persistenthost.ErrOwnershipInconclusive), nil, false},
		{"mixed failures", errors.Join(unclean, errors.New("disk full")), nil, false},
	} {
		for _, action := range []string{"restore", "resume"} {
			t.Run(tc.name+"/"+action, func(t *testing.T) {
				mgr, store, _ := newChatManager(t, &recordingLauncher{startErr: tc.startErr})
				var log bytes.Buffer
				mgr.logger = slog.New(slog.NewTextHandler(&log, nil))
				seedChatResumeSession(store, domain.ActivityExited)
				project := store.projects["mer"]
				project.Config.Env = tc.env
				store.projects["mer"] = project

				var err error
				if action == "resume" {
					_, err = mgr.ResumeAgentWithMode(context.Background(), "mer-1")
				} else {
					rec := store.sessions["mer-1"]
					rec.IsTerminated = true
					store.sessions["mer-1"] = rec
					_, err = mgr.RestoreWithSettings(context.Background(), "mer-1", RestoreSettings{})
				}

				if !errors.Is(err, ports.ErrChatRecoveryInconclusive) {
					t.Fatalf("%s = %v, want ErrChatRecoveryInconclusive", action, err)
				}
				if got := errors.Is(err, ErrRestartRequired); got != tc.want {
					t.Fatalf("%s = %v, restart required = %v, want %v", action, err, got, tc.want)
				}
				if tc.want && !strings.Contains(log.String(), "without proving provider-tree cleanup") {
					t.Fatalf("log lacks the detail the reply drops:\n%s", log.String())
				}
			})
		}
	}
}

func TestConnectedAgentStopFailureKeepsItsOwnError(t *testing.T) {
	m, store, launcher := newMoveOfALostAgent(t, false)
	launcher.live = true
	rec := store.sessions["mer-1"]
	rec.Activity.State = domain.ActivityActive
	cause := errors.New("the provider stop timed out")
	if !m.agentMayStillRun(rec) {
		t.Fatal("fixture must have an agent that may still run")
	}
	err := m.settleStopWithoutHost(context.Background(), rec, cause)
	if !errors.Is(err, cause) || errors.Is(err, ErrRestartRequired) {
		t.Fatalf("connected agent stop = %v, want its original error without restart advice", err)
	}
}
