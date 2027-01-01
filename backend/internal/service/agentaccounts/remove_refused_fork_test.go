package agentaccounts

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// A refused removal changes nothing, and says why it was refused.
func TestARefusedRemovalKeepsTheAccountItsFolderAndItsSignIn(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	claude := &fakeClaude{signedInAs: map[string]string{"": "a@example.com"}}
	store := &memStore{defaults: map[domain.AgentAccountProvider]string{}, bindings: map[domain.SessionID]string{}}
	svc := New(store, []ports.AgentAccountProviderCLI{claude}, root, fakeTerminals{}, nil)
	start, err := svc.StartLogin(ctx, domain.AgentAccountProviderClaude, LoginRequest{})
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "claude", start.OperationID)
	claude.signedInAs[home] = "b@example.com"
	if status, _, err := svc.VerifyLogin(ctx, start.OperationID); err != nil || status != LoginComplete {
		t.Fatalf("sign-in = %q, %v", status, err)
	}
	svc.SetAgentStopper(func(context.Context, string) error {
		return errors.Join(errors.New("session s1"), ports.ErrAgentAccountStopUnproven)
	})

	err = svc.Remove(ctx, start.OperationID)
	if !errors.Is(err, ports.ErrAgentAccountInUse) || !errors.Is(err, ports.ErrAgentAccountStopUnproven) {
		t.Fatalf("Remove = %v, want it refused for a stopped session", err)
	}
	accounts, err := store.ListAgentAccounts(ctx)
	if err != nil || len(accounts) != 1 || accounts[0].ID != start.OperationID {
		t.Fatalf("accounts = %+v, %v, want it kept", accounts, err)
	}
	if _, err := os.Stat(home); err != nil {
		t.Fatalf("the account's folder: %v", err)
	}
	if claude.signedInAs[home] != "b@example.com" {
		t.Fatal("the account was signed out")
	}
}
