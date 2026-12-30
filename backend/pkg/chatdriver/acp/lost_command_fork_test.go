package acp

import (
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// The agent is a real process on a real host, and is killed while a command it
// started outside any turn runs.
func TestACommandFailsWhenItsAgentIsKilled(t *testing.T) {
	for name, serviceRuns := range map[string]bool{"while the service runs": true, "while the service is stopped": false} {
		t.Run(name, func(t *testing.T) {
			chat := newHostedChat(t)
			chat.hostGone = func(id domain.SessionID) bool { return persistenthost.Gone(chat.folder, string(id)) }
			chat.restart()
			status := func() domain.ActivityStatus {
				if _, rows := chat.snapshot(); len(rows) == 1 {
					return rows[0].Status
				}
				return ""
			}
			becomes := func(want domain.ActivityStatus, when string) {
				t.Helper()
				eventually(t, "the command never read "+string(want)+" "+when, func() bool { return status() == want })
			}
			chat.writeUpdate(runningCommand("call-1"))
			becomes(domain.ActivityStatusRunning, "at its start")
			if serviceRuns {
				chat.killAgent()
				becomes(domain.ActivityStatusFailed, "after the kill")
			}
			chat.stop()
			if !serviceRuns {
				chat.killAgent()
			}
			chat.start()
			becomes(domain.ActivityStatusFailed, "after the next start")
		})
	}
}
