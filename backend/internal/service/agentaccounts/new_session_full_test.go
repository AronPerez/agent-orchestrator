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

// The queue list asks without reading, so it must never wait on a provider's
// CLI, even when the default account looks signed out and a stand-in is needed.
func TestNewSessionFullWithoutReadingNeverProbes(t *testing.T) {
	svc, store, provider := sessionLimitsFixture(t)
	ctx := context.Background()
	now := time.Now()
	svc.now = func() time.Time { return now }
	resets := now.Add(48 * time.Hour)
	provider.read = func(context.Context, string) (domain.AgentAccountLimits, error) {
		return domain.AgentAccountLimits{Windows: []domain.AgentAccountLimitWindow{{ID: "weekly", UsedPercent: 100, ResetsAt: &resets}}}, nil
	}
	// Read the stand-in-to-be, then sign the default out and read that.
	store.defaults[domain.AgentAccountProviderClaude] = "b"
	svc.NewSessionFull(ctx, domain.HarnessClaudeCode, "", true)
	store.defaults[domain.AgentAccountProviderClaude] = "a"
	delete(provider.signedInAs, "/account-a")
	svc.NewSessionFull(ctx, domain.HarnessClaudeCode, "", true)

	// Both readings are now old.
	now = now.Add(time.Hour)
	probes := len(provider.homes)
	full, _ := svc.NewSessionFull(ctx, domain.HarnessClaudeCode, "", false)
	if len(provider.homes) != probes {
		t.Fatalf("probed %v while only asked what is known", provider.homes[probes:])
	}
	if !full {
		t.Fatal("the cached stand-in is at its limit")
	}
}

func TestNewSessionFullJudgesTheStandInOfADefaultFoundSignedOut(t *testing.T) {
	svc, _, provider := sessionLimitsFixture(t)
	resets := time.Now().Add(time.Hour)
	provider.read = func(context.Context, string) (domain.AgentAccountLimits, error) {
		return domain.AgentAccountLimits{Windows: []domain.AgentAccountLimitWindow{{ID: "weekly", UsedPercent: 100, ResetsAt: &resets}}}, nil
	}
	delete(provider.signedInAs, "/account-a")
	if full, _ := svc.NewSessionFull(context.Background(), domain.HarnessClaudeCode, "", true); !full {
		t.Fatal("a session would start on the stand-in, which is at its limit")
	}
}
