package orchestratorpolicy

import (
	"strings"
	"testing"
)

func TestOrchestratorHelpRequestsThatRun(t *testing.T) {
	policy, expand := blockFixture(t)
	for _, command := range []string{
		// git shows help or its version for these, whatever follows.
		"git --help", "git -h", "git --version", "git -v", "git --help push", "git -h push origin HEAD", "git -v commit -am wip",
		"git --version push", "git --no-pager --help push", "git -C /REPO --help push",
		// git reads --help right after a command as a request for its help page.
		"git push --help", "git push --help origin HEAD", "git commit --help", "git stash --help", "git remote --help", "git config --help",
		"git -C /REPO -c a=b push --help", "git help push",
		// Global options that take the next word as their value.
		"git --attr-source HEAD log", "git --shallow-file /tmp/shallow status",
		// ao's help and version.
		"ao --help", "ao -h", "ao --version", "ao --json --help", "ao help pane run", "ao pane --help", "ao pane -h",
		"ao pane --json --help", "ao spawn --help", "ao help pty-host x",
	} {
		if reason := policy.Command(expand(command), ""); reason != "" {
			t.Errorf("Command(%q) is blocked: %s", command, reason)
		}
	}
}

func TestOrchestratorHelpWordsElsewhereReadAsOrdinaryCommands(t *testing.T) {
	policy, expand := blockFixture(t)
	for command, want := range map[string]string{
		// git does not show help for these.
		"git push -o --help origin HEAD": "can't push", "git push --push-option --help origin HEAD": "can't push",
		"git commit -m --help": "git commit changes", "git commit -am --help": "git commit changes", "git commit --message --help -a": "git commit changes",
		"git tag -m --help v1": "git tag changes", "git stash push -m --help": "git stash changes",
		"git config user.name --help": "git config changes", "git push -- --help": "can't push", "git ext a --help": "git ext changes",
		"git push origin HEAD --help": "can't push", "git commit -a -m x --help": "git commit changes", "git remote add --help": "git remote changes",
		"git push --help=all": "can't push", "git push \"--help$X\"": "can't push", "git --help$X push": "can't push",
		// Global options that take the next word as their value.
		"git --shallow-file --help push": "can't push", "git --shallow-file log push": "can't push",
		"git --attr-source --help push": "can't push", "git --attr-source log push": "can't push",
		"git --super-prefix log push": "can't push", "git --namespace --help push": "can't push",
		// ao's help word counts only on its own.
		"ao pane --url --help": "not available", "ao -h -h=false stop": "not available", "ao --help --help=false stop": "not available", "ao --help x pty-host s d sh": "not available",
		"ao --version x pty-host s d sh": "not available", "ao --help pane run t ls": "not available", "ao --help token create --name x": "not available",
		"ao pane --help --help=false run t ls": "not available", "ao pane --help run t ls": "not available", "ao pane -h run t ls": "not available",
		"ao token --help create --name x": "not available", "ao --json pane --json --help --help=false run t ls": "not available",
		"ao --help $X": "not available", "ao pane --help $X": "not available", "echo x | xargs ao --help": "not available",
		"echo x | xargs ao pane -h": "not available", "ao pane --help --json$X": "not available",
		// A computed word is never a help word.
		"git \"$H\" push": "name the git command directly", "ao \"--help$X\"": "name the ao command directly",
		"ao pane \"--help$X\"": "name the ao pane subcommand directly",
		// A help flag changes nothing about the other checks.
		"gh api --help -X DELETE repos/o/r": "gh api", "ao pane split t --help --run ls": "--run",
	} {
		reason := policy.Command(expand(command), "")
		if !strings.Contains(reason, want) {
			t.Errorf("Command(%q) = %q, want a reason with %q", command, reason, want)
		}
	}
}
