package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/aoagents/agent-orchestrator/backend/internal/cli"
	"github.com/aoagents/agent-orchestrator/backend/internal/daemon"
	"github.com/aoagents/agent-orchestrator/backend/internal/verification"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "--desktop-log-drain" {
		signal.Ignore(syscall.SIGPIPE)
		daemon.DrainDesktopLog(context.Background(), os.Args[2], os.Stdin, os.Stderr)
		return
	}
	if handled, code, err := verification.RunLinuxSupervisorIfRequested(os.Args); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		os.Exit(code)
	}
	if err := cli.Execute(); err != nil {
		cli.PrintError(os.Stderr, err)
		os.Exit(cli.ExitCode(err))
	}
}
