package sessionmanager

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type settlingHealthCheckLauncher struct {
	healthCheckLauncher
	settled   []domain.SessionID
	settleErr error
}

func (l *settlingHealthCheckLauncher) SettleLostAgent(_ context.Context, id domain.SessionID) error {
	l.settled = append(l.settled, id)
	return l.settleErr
}

// The start check closes a chat's open work only when its host is proven gone.
func TestStartupHealthSettlesOnlyAChatWhoseHostIsGone(t *testing.T) {
	for name, tc := range map[string]struct {
		probe     error
		settleErr error
		want      []domain.SessionID
		exited    bool
	}{
		"the host is gone":            {probe: ports.ErrChatHostNotRunning, want: []domain.SessionID{"mer-chat"}, exited: true},
		"a failed close still stops":  {probe: ports.ErrChatHostNotRunning, settleErr: errors.New("busy"), want: []domain.SessionID{"mer-chat"}, exited: true},
		"the host may still be alive": {probe: ports.ErrChatRecoveryInconclusive},
		"the chat was reattached":     {},
	} {
		t.Run(name, func(t *testing.T) {
			m, st, _, _ := newLifecycleManager()
			launcher := &settlingHealthCheckLauncher{healthCheckLauncher: healthCheckLauncher{err: tc.probe}, settleErr: tc.settleErr}
			m.chat = launcher
			rec := domain.SessionRecord{
				ID: "mer-chat", ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
				Metadata: domain.SessionMetadata{WorkspacePath: "/ws/chat", Branch: "ao/chat/root", ProviderConversationID: "thread-1"},
				Activity: domain.Activity{State: domain.ActivityActive},
			}
			st.sessions[rec.ID] = rec

			_ = m.checkSessionHealth(context.Background(), rec)

			if !slices.Equal(launcher.settled, tc.want) {
				t.Fatalf("settled = %v, want %v", launcher.settled, tc.want)
			}
			if got := st.sessions[rec.ID].Activity.State == domain.ActivityExited; got != tc.exited {
				t.Fatalf("exited = %v, want %v", got, tc.exited)
			}
		})
	}
}
