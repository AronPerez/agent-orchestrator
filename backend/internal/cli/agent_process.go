package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

const supervisedExitReportTimeout = 5 * time.Second

func newAgentProcessCommand(ctx *commandContext) *cobra.Command {
	root := &cobra.Command{
		Use:    "agent-process",
		Short:  "Run an Orchestrator-managed agent process (internal)",
		Hidden: true,
	}
	root.AddCommand(newAgentProcessSuperviseCommand(ctx))
	return root
}

func newAgentProcessSuperviseCommand(ctx *commandContext) *cobra.Command {
	var sessionID string
	var reviewID string
	var activityReviewID string
	var launchID string
	cmd := &cobra.Command{
		Use:    "supervise (--session <id>|--review <id>) [--activity-review <id>] --launch <id> -- <command> [args...]",
		Short:  "Supervise one managed agent process (internal)",
		Hidden: true,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return usageError{fmt.Errorf("agent command is required")}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			// The exit report names a session owned by the local daemon: AO_URL is
			// ignored, --url is refused, and neither ever reaches the child.
			if err := ctx.pinToLocalDaemon("ao agent-process supervise"); err != nil {
				return err
			}
			sessionID = strings.TrimSpace(sessionID)
			reviewID = strings.TrimSpace(reviewID)
			activityReviewID = strings.TrimSpace(activityReviewID)
			launchID = strings.TrimSpace(launchID)
			if (sessionID == "") == (reviewID == "") {
				return usageError{fmt.Errorf("exactly one of --session or --review is required")}
			}
			if activityReviewID != "" && sessionID == "" {
				return usageError{fmt.Errorf("--activity-review requires --session")}
			}
			activityID := sessionID
			if activityID == "" {
				activityID = reviewID
			}
			if !sessionIDPattern.MatchString(activityID) {
				return usageError{fmt.Errorf("invalid activity id")}
			}
			if activityReviewID != "" && !sessionIDPattern.MatchString(activityReviewID) {
				return usageError{fmt.Errorf("invalid review activity id")}
			}
			if !sessionIDPattern.MatchString(strings.TrimSpace(launchID)) {
				return usageError{fmt.Errorf("invalid launch id")}
			}
			if activityReviewID == "" {
				activityReviewID = reviewID
			}
			ctx.runSupervisedProcess(cmd.Context(), sessionID, activityReviewID, launchID, args)
			return nil
		},
	}
	cmd.Flags().StringVar(&sessionID, "session", "", "Orchestrator-managed session id")
	cmd.Flags().StringVar(&reviewID, "review", "", "Orchestrator review id")
	cmd.Flags().StringVar(&activityReviewID, "activity-review", "", "Orchestrator review id to receive process activity")
	cmd.Flags().StringVar(&launchID, "launch", "", "Orchestrator process launch id")
	return cmd
}

func (c *commandContext) runSupervisedProcess(ctx context.Context, sessionID, reviewID, launchID string, argv []string) {
	child := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec,forbidigo // interactive CLI child must inherit the caller's console.
	child.Stdin = c.deps.In
	child.Stdout = c.deps.Out
	child.Stderr = c.deps.Err

	// The child shares the terminal foreground process group and therefore
	// receives Ctrl-C directly. Consume the supervisor's copy so it remains
	// alive long enough to reap the child and publish the exit observation.
	// A stop hangs up on both and then tells both to end, and a terminal that goes
	// away hangs up on its session leader alone, which is this supervisor. Outlive
	// those too: our end would hang up on the child again, and a child that goes on
	// keeps its group's leader, by which a stop can tell the group is ours.
	signals := make(chan os.Signal, len(supervisedSignals))
	for _, s := range supervisedSignals {
		if !signal.Ignored(s) { // The child ignores it too, unless we catch it.
			signal.Notify(signals, s)
		}
	}
	if err := child.Start(); err != nil {
		signal.Stop(signals)
		_, _ = fmt.Fprintf(c.deps.Err, "ao: start managed agent: %v\n", err)
		c.reportSupervisedExit(sessionID, reviewID, launchID, true)
		return
	}

	told := make(chan bool)
	go func() {
		heard := false
		for s := range signals {
			if s != os.Interrupt {
				heard = true
				outlive(s, child.Process, c.deps.In)
			}
		}
		told <- heard
	}()
	failed := crashed(child.Wait())
	signal.Stop(signals)
	close(signals)

	// An agent that was told to end or lost its terminal did not end on its own, so
	// there is nothing to report. It can end with its input before we hear of it.
	if <-told || terminalGone(c.deps.In) {
		return
	}
	c.reportSupervisedExit(sessionID, reviewID, launchID, failed)
}

func crashed(err error) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return err != nil
	}
	if status, ok := exit.Sys().(syscall.WaitStatus); ok && status.Signaled() && status.Signal() == syscall.SIGINT {
		return false
	}
	code := exit.ExitCode()
	return code != 130 && code != 0xC000013A
}

func (c *commandContext) reportSupervisedExit(sessionID, reviewID, launchID string, failed bool) {
	ctx, cancel := context.WithTimeout(context.Background(), supervisedExitReportTimeout)
	defer cancel()
	activityID := sessionID
	path := "sessions/" + url.PathEscape(sessionID) + "/activity"
	event := "process-exited"
	if failed {
		event = "process-failed"
	}
	var req any = setActivityAPIRequest{State: "exited", Event: event, LaunchID: launchID}
	if reviewID != "" {
		activityID = reviewID
		path = "reviews/" + url.PathEscape(reviewID) + "/activity"
		req = setReviewActivityAPIRequest{State: "exited", Event: "process-exited", LaunchID: launchID}
	}
	if err := c.postJSON(ctx, path, req, nil); err != nil {
		// Reconciliation will recover this event from process absence. Keep the
		// delivery failure visible without preventing the terminal's shell.
		c.reportHookFailure("agent-process", "process-exited", activityID, err)
	}
}
