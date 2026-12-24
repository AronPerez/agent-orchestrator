package proctree

import (
	"context"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
)

// Only made-up processes here: every signal is recorded, none is sent.

// Kill never signals this process, and does not report it gone.
func TestKillLeavesThisProcessAlone(t *testing.T) {
	var signalled []int
	table := map[int]procmem.Identity{os.Getpid(): {PPID: 1, Start: "self"}}
	hooks := Hooks{
		Identities: func(context.Context) (map[int]procmem.Identity, error) { return table, nil },
		Kill:       func(pid int) error { signalled = append(signalled, pid); return nil },
		Wait:       10 * time.Millisecond,
		Poll:       time.Millisecond,
	}
	left, err := Kill(context.Background(), []Process{{PID: os.Getpid(), Start: "self"}}, hooks)
	if err != nil || len(left) != 1 || len(signalled) != 0 {
		t.Fatalf("Kill = %v, %v, signalled %v; want this process left and unsignalled", left, err, signalled)
	}
}

// A reading that fails part way can have added this process before it failed.
// That is still a refusal: a tree returned with it would be resumed or kept.
func TestHoldRefusesThisProcessFromAFailedReading(t *testing.T) {
	self := os.Getpid()
	table := map[int]procmem.Identity{
		9000001: {PPID: 1, Start: "root"},
		self:    {PPID: 9000001, Start: "self"},
		// A child of this process whose identity cannot be read ends the reading.
		9000002: {PPID: self},
	}
	var signalled []int
	hooks := Hooks{
		Identities: func(context.Context) (map[int]procmem.Identity, error) { return table, nil },
		Freeze:     func(pid int) error { signalled = append(signalled, pid); return nil },
	}
	tree, err := Hold(context.Background(), []Process{{PID: 9000001, Start: "root"}}, hooks)
	holdsSelf := slices.ContainsFunc(tree, func(p Process) bool { return p.PID == self })
	if !errors.Is(err, ErrHoldsSelf) || holdsSelf || len(signalled) != 0 {
		t.Fatalf("Hold = %v, %v, signalled %v; want a refusal without this process", tree, err, signalled)
	}
}
