package sessionmanager

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func TestBriefSenderOnAnotherComputerOnlyForAWorkerItStarts(t *testing.T) {
	run := domain.AutomationRunID("run-1")
	from := ports.RemoteSender{Name: "repo-2 on laptop", Host: domain.SenderHost{HostID: "h_laptop", SessionID: "repo-2"}}
	for _, tc := range []struct {
		name   string
		caller string
		edit   func(*ports.SpawnConfig)
		want   ports.RemoteSender
	}{
		{name: "worker", edit: func(*ports.SpawnConfig) {}, want: from},
		{name: "a session of this computer calls", caller: "ao-1", edit: func(*ports.SpawnConfig) {}},
		{name: "nobody named", edit: func(c *ports.SpawnConfig) { c.SenderName, c.SenderHost = "", domain.SenderHost{} }},
		{name: "orchestrator", edit: func(c *ports.SpawnConfig) { c.Kind = domain.KindOrchestrator }},
		{name: "subagent", edit: func(c *ports.SpawnConfig) { c.Kind = domain.KindSubagent }},
		{name: "automation run", edit: func(c *ports.SpawnConfig) { c.AutomationRunID = &run }},
		{name: "moved from another machine", edit: func(c *ports.SpawnConfig) { c.MovedHere = true }},
		{name: "transfer", edit: func(c *ports.SpawnConfig) { c.Transfer = &ports.SpawnTransfer{} }},
		{name: "fork", edit: func(c *ports.SpawnConfig) { c.Fork = &ports.SpawnFork{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ports.SpawnConfig{Kind: domain.KindWorker, SenderName: from.Name, SenderHost: from.Host}
			tc.edit(&cfg)
			if got := ports.RemoteBriefSender(withBriefSender(caller.With(context.Background(), tc.caller), cfg)); got != tc.want {
				t.Fatalf("sender = %+v, want %+v", got, tc.want)
			}
		})
	}
}
