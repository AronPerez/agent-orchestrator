//go:build !windows

package acp

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

func TestAResumeAfterASharedHostWasKilledAsksForARestart(t *testing.T) {
	s := newTaskWhoseAgentOutlivesItsHost(t)
	s.svc.StopAll(t.Context())
	s.shareHost()
	s.killHostAndAgent()
	s.startAgain()
	s.requireBlockedUntilTheComputerRestarts()

	records, err := filepath.Glob(filepath.Join(s.hostedChat.folder, "*-servers", "chat-hosts", "*", "host.launch.*.ready.json"))
	if err != nil || len(records) != 1 {
		t.Fatalf("launch records = %v (%v), want one", records, err)
	}
	if err := os.WriteFile(records[0], []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = s.manager.ResumeAgentWithMode(t.Context(), s.session)
	if !errors.Is(err, ports.ErrChatRecoveryInconclusive) || errors.Is(err, sessionmanager.ErrRestartRequired) {
		t.Errorf("Resume with a record that cannot be read = %v, want it refused without the restart advice", err)
	}
}
