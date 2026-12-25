package orchestratorshell_test

import (
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/localshell"
)

func TestAOHelpRequestsInTheSharedRules(t *testing.T) {
	artifacts := "/nonexistent-ao/artifacts/ao-1"
	for command, want := range map[string]bool{
		"ao --help": true, "ao -h": true, "ao --version": true, "ao --json --help": true,
		"ao help pane run": true, "ao help pty-host x": true, "ao pane --help": true, "ao pane -h": true, "ao pane --json --help": true,

		"ao pane --url --help":                 false,
		"ao -h -h=false stop":                  false,
		"ao --help x pty-host s d sh":          false,
		"ao --help pane run t ls":              false,
		"ao pane --help --help=false run t ls": false,
		"ao pane -h run t ls":                  false,
		"ao token --help create --name x":      false,
		"ao --help \"$X\"":                     false,
		"ao \"--help$X\"":                      false,
		"ao pane \"--help$X\"":                 false,

		"gh api --help repos/o/r":           true,
		"gh api --help -X DELETE repos/o/r": false,
		"ao pane split t --help":            true,
		"ao pane split t --help --run ls":   false,
	} {
		if ok, reason := localshell.Orchestrator.Allowed(command, artifacts); ok != want {
			t.Errorf("Allowed(%q) = %v (%s), want %v", command, ok, reason, want)
		}
	}
	for path, want := range map[string]bool{"--help": true, "-h": true, "--version": true, "stop": false} {
		if got := localshell.Orchestrator.AOCommandAllowed(path); got != want {
			t.Errorf("AOCommandAllowed(%q) = %v, want %v", path, got, want)
		}
	}
}
