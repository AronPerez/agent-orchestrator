//go:build windows

package cli

import (
	"context"

	"github.com/spf13/cobra"
)

// agy's sandbox queue (sandbox_queue.go) relies on POSIX file semantics and
// agy's POSIX terminal sandbox, so Windows keeps each command's own error.

type daemonRequests struct{}

func trackDaemonRequests(deps Deps) (Deps, *daemonRequests) { return deps, nil }

func queueSandboxedCommand(Deps, *cobra.Command, []string, error, *daemonRequests) bool { return false }

func (c *commandContext) drainSandboxQueue(context.Context, string) {}

func (c *commandContext) drainSandboxQueueLater(context.Context, string) {}
