package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/aoagents/agent-orchestrator/backend/internal/cli"
	"github.com/aoagents/agent-orchestrator/backend/internal/daemon"
	"github.com/aoagents/agent-orchestrator/backend/internal/verification"
)

func main() {
	if (len(os.Args) == 3 || len(os.Args) == 4) && os.Args[1] == "--desktop-log-drain" {
		signal.Ignore(syscall.SIGPIPE)
		var input io.ReadCloser = os.Stdin
		if len(os.Args) == 4 {
			pipe, err := acceptDesktopLogPipe(os.Args[3])
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			input = pipe
		}
		daemon.DrainDesktopLog(context.Background(), os.Args[2], input, os.Stderr)
		_ = input.Close()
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
