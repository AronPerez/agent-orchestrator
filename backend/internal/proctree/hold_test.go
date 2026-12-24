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

// A tree holding this process is refused at the reading that shows it, before
// anything in it is signalled: ending the rest of it can end this process too.
func TestKillSignalsNothingOfATreeHoldingThisProcess(t *testing.T) {
	self := os.Getpid()
	root := Process{PID: 9000001, Start: "root"}
	for name, tc := range map[string]struct {
		tree  []Process
		table map[int]procmem.Identity
	}{
		"captured with it": {
			tree:  []Process{root, {PID: self, Start: "self"}},
			table: map[int]procmem.Identity{root.PID: {PPID: 1, Start: "root"}, self: {PPID: root.PID, Start: "self"}},
		},
		"found by the kill's reading": {
			tree:  []Process{root},
			table: map[int]procmem.Identity{root.PID: {PPID: 1, Start: "root"}, self: {PPID: root.PID, Start: "self"}},
		},
		"from a failed reading": {
			tree: []Process{root},
			table: map[int]procmem.Identity{
				root.PID: {PPID: 1, Start: "root"},
				self:     {PPID: root.PID, Start: "self"},
				9000002:  {PPID: self},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			var signalled []int
			hooks := Hooks{
				Identities: func(context.Context) (map[int]procmem.Identity, error) { return tc.table, nil },
				Kill:       func(pid int) error { signalled = append(signalled, pid); return nil },
				Wait:       10 * time.Millisecond,
				Poll:       time.Millisecond,
			}
			left, err := Kill(context.Background(), tc.tree, hooks)
			holdsSelf := slices.ContainsFunc(left, func(p Process) bool { return p.PID == self })
			if !errors.Is(err, ErrHoldsSelf) || !holdsSelf || len(signalled) != 0 {
				t.Fatalf("Kill = %v, %v, signalled %v; want a refusal that signals nothing", left, err, signalled)
			}
		})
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
