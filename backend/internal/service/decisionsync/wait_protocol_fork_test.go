package decisionsync_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/service/decisionsync"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestDecisionWaitNegotiatesOnlyWithExclusiveStore(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "unlocked", true: "exclusive"}[enabled], func(t *testing.T) {
			store := sqlitetest.MustOpen(t)
			if gate, ok := any(store).(interface{ SetDecisionWaitAvailable(bool) }); ok {
				gate.SetDecisionWaitAvailable(enabled)
			}
			server := decisionsync.NewServer(decisionsync.ServerDeps{Ledger: store, HostID: "h_peer"})
			resp, err := server.Exchange(context.Background(), "h_local", decisionsync.ExchangeRequest{Protocol: 2, HostID: "h_local"})
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if enabled {
				want = 2
			}
			if resp.Protocol != want {
				t.Fatalf("exchange protocol = %d, want %d", resp.Protocol, want)
			}
			raw, err := json.Marshal(resp)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				t.Fatal(err)
			}
			if _, found := fields["waitState"]; found != enabled {
				t.Fatalf("wait-state metadata present = %v, want %v", found, enabled)
			}
		})
	}
}
