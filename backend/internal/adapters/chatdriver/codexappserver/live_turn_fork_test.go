package codexappserver

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// The host saw which threads were mid-turn while AO was detached. Only this
// thread's own turn keeps it from taking a message.
func TestReconnectReportsATurnOfItsOwnThread(t *testing.T) {
	for name, tc := range map[string]struct {
		activeTurn bool
		threads    []string
		want       bool
	}{
		"idle":                       {},
		"this thread":                {activeTurn: true, threads: []string{"thread-survived"}, want: true},
		"only a subagent's thread":   {activeTurn: true, threads: []string{"thread-child"}},
		"host that names no threads": {activeTurn: true, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			d, srv := newTestDriver(t)
			srv.replyError("initialize", -32600, "Already initialized")
			proc, err := d.spawn(context.Background(), "codex", "/tmp/ws", nil)
			if err != nil {
				t.Fatal(err)
			}
			d.persistent = true
			d.connectHost = func(context.Context, persistenthost.Config) (*persistenthost.Transport, error) {
				return &persistenthost.Transport{
					Stdin: proc.stdin, Stdout: proc.stdout, Reconnected: true, NextRequestID: 41,
					ActiveTurn: tc.activeTurn, ActiveTurnThreads: tc.threads,
				}, nil
			}
			conv, err := d.Reconnect(context.Background(), ports.ChatResumeConfig{
				SessionID: "ao-reconnect", ProviderConversationID: "thread-survived",
				DataDir: t.TempDir(), WorkspacePath: "/tmp/ws",
			})
			if err != nil {
				t.Fatalf("Reconnect: %v", err)
			}
			defer func() { _ = conv.Close() }()
			live := conv.(ports.ChatLiveTurnReporter)
			if got := live.LiveTurnActive(); got != tc.want {
				t.Fatalf("LiveTurnActive() = %v, want %v", got, tc.want)
			}
			if !tc.want {
				return
			}
			// The queue is asked again on this event, so the turn must be gone by then.
			srv.push(`{"method":"turn/completed","params":{"threadId":"thread-survived","turn":{"id":"own-turn","status":"completed"}}}`)
			nextEvent(t, conv.Events(), ports.ChatEventTurnCompleted)
			if live.LiveTurnActive() {
				t.Fatal("LiveTurnActive() = true after the turn completed")
			}
		})
	}
}
