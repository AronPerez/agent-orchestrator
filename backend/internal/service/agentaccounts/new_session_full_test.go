package agentaccounts

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A new session starts on the default account, so that account's limits count,
// however much room another one has.
func TestNewSessionFullJudgesTheDefaultAccount(t *testing.T) {
	svc, store, provider := sessionLimitsFixture(t)
	ctx := context.Background()
	resets := time.Now().Add(time.Hour)
	reads := 0
	provider.read = func(_ context.Context, home string) (domain.AgentAccountLimits, error) {
		reads++
		used := 10.0
		if home == "/account-a" {
			used = 100
		}
		return domain.AgentAccountLimits{Windows: []domain.AgentAccountLimitWindow{{ID: "weekly", UsedPercent: used, ResetsAt: &resets}}}, nil
	}

	// Without leave to read, nothing is known and nothing is held.
	if full, _ := svc.NewSessionFull(ctx, domain.HarnessClaudeCode, "", false); full || reads != 0 {
		t.Fatalf("full = %v after %d reads, want an unread account to have room", full, reads)
	}
	full, until := svc.NewSessionFull(ctx, domain.HarnessClaudeCode, "", true)
	if !full || until == nil || !until.Equal(resets) {
		t.Fatalf("full = %v until %v, want the default account's limit", full, until)
	}
	// The reading is reused.
	if full, _ := svc.NewSessionFull(ctx, domain.HarnessClaudeCode, "", true); !full || reads != 1 {
		t.Fatalf("full = %v after %d reads, want one read", full, reads)
	}

	store.defaults[domain.AgentAccountProviderClaude] = "b"
	if full, _ := svc.NewSessionFull(ctx, domain.HarnessClaudeCode, "", true); full {
		t.Fatal("the new default has room")
	}
	if full, _ := svc.NewSessionFull(ctx, domain.AgentHarness("aider"), "", true); full {
		t.Fatal("an agent without accounts is never full")
	}
}
