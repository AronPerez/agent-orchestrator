package localshell

import (
	"strings"
	"testing"
)

func TestAnOrchestratorNamesTheSubcommandOfAListedGroupDirectly(t *testing.T) {
	policy := Policy("", "")
	for command, group := range map[string]string{
		`ao decision "$x"`:                  "decision",
		`ao --json decision "$x"`:           "decision",
		`ao decision --json "$x"`:           "decision",
		`zsh -lc 'ao decision "$x"'`:        "decision",
		`zsh -lc 'ao --json decision "$x"'`: "decision",
		`zsh -lc 'ao decision --json "$x"'`: "decision",
		`echo ls | xargs ao decision`:       "decision",
		`ao review "$x"`:                    "review",
	} {
		want := "name the ao " + group + " subcommand directly"
		if reason := policy.Command(command, ""); !strings.Contains(reason, want) {
			t.Errorf("Command(%q) = %q, want a reason with %q", command, reason, want)
		}
	}
	// A word after the subcommand, or in a group allowed as a whole, may be computed.
	for _, command := range []string{`ao review ls "$id"`, `ao session get "$id"`, `ao session "$x"`} {
		if reason := policy.Command(command, ""); reason != "" {
			t.Errorf("Command(%q) = %q, want it to run", command, reason)
		}
	}
}
