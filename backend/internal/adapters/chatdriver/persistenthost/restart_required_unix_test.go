//go:build !windows

package persistenthost

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func TestOnlyRestartRequiredAcceptsOnlyAnUncleanExitOnThisBoot(t *testing.T) {
	boot := func() (string, error) { return "test:this-boot", nil }
	unreadable := func() (string, error) { return "", errors.New("unreadable") }
	gone := func(int) bool { return true }
	running := func(int) bool { return false }
	probe := func(stored string, exited func(int) bool, current func() (string, error)) error {
		return admittedHostOwnershipError(launchReady{HostPID: 41, BootID: stored}, exited, current, false)
	}
	unclean := probe("test:this-boot", gone, boot)
	noStoredBoot := probe("", gone, boot)
	label := func(err error) error {
		return fmt.Errorf("resume chat: %w: persistent ACP host: %w", ports.ErrChatRecoveryInconclusive, err)
	}

	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"unclean exit on this boot", unclean, true},
		{"as a restore reports it", label(unclean), true},
		{"two of them", label(errors.Join(unclean, unclean)), true},
		{"no stored boot identity", label(noStoredBoot), false},
		{"boot identity unreadable", label(probe("test:this-boot", gone, unreadable)), false},
		{"process not proven absent", label(probe("test:this-boot", running, boot)), false},
		{"joined to another cause", label(errors.Join(unclean, noStoredBoot)), false},
		{"joined to another failure", errors.Join(label(unclean), errors.New("disk full")), false},
		{"only the label", ports.ErrChatRecoveryInconclusive, false},
		{"nothing", nil, false},
	} {
		if got := OnlyRestartRequired(tc.err); got != tc.want {
			t.Errorf("%s: OnlyRestartRequired(%v) = %v, want %v", tc.name, tc.err, got, tc.want)
		}
	}
}

// The probe joins one error per launch record, so ask through the real path.
func TestConnectAfterUncleanExitNeedsARestart(t *testing.T) {
	dataDir := t.TempDir()
	sessionID := "unclean-exit"
	for range 2 {
		dead := exec.Command("true")
		if err := dead.Run(); err != nil {
			t.Fatal(err)
		}
		token, err := reserveLaunchIntent(dataDir, sessionID)
		if err != nil {
			t.Fatal(err)
		}
		if err := publishLaunchReady(dataDir, sessionID, token, dead.Process.Pid); err != nil {
			t.Fatal(err)
		}
	}

	_, err := ConnectOrStart(context.Background(), Config{
		SessionID: sessionID, DataDir: dataDir, Workdir: t.TempDir(), ReconnectOnly: true,
	})
	if !errors.Is(err, ErrOwnershipInconclusive) || !OnlyRestartRequired(err) {
		t.Fatalf("ConnectOrStart = %v, want a block only a restart clears", err)
	}
}
