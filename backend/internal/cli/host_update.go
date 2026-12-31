package cli

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

func newHostUpdateCommand(c *commandContext) *cobra.Command {
	parent := &cobra.Command{Use: "host-update", Hidden: true}
	var desktop bool
	prepare := &cobra.Command{
		Use:  "prepare",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := c.refuseDaemonURLFlag(); err != nil {
				return err
			}
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			candidate, err := c.deps.Executable()
			if err != nil {
				return err
			}
			previous, pid := c.previousHostRelease(cmd.Context(), cfg.DataDir, candidate)
			lockUnsupported, err := sqlite.RecordHostUpdate(candidate, cfg.DataDir, previous, pid, desktop)
			if err != nil {
				return err
			}
			if lockUnsupported {
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(), "Automatic recovery is unavailable because the data folder does not support file locking.")
				_, err := fmt.Fprintln(cmd.OutOrStdout(), "lock-unsupported")
				return err
			}
			if previous == "" {
				_, _ = fmt.Fprintln(cmd.ErrOrStderr(), unverifiedHostNotice(candidate))
			}
			return nil
		},
	}
	prepare.Flags().BoolVar(&desktop, "staged", false, "The desktop starts the update after setup exits")
	var pid int
	var installer bool
	var preparedRelease string
	restore := &cobra.Command{
		Use:  "restore",
		Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := c.refuseDaemonURLFlag(); err != nil {
				return err
			}
			cfg, err := config.Load()
			if err != nil {
				return err
			}
			candidate, err := c.deps.Executable()
			if err != nil {
				return err
			}
			var result sqlite.HostUpdateRecovery
			if preparedRelease != "" {
				result, err = sqlite.RestorePreparedHostUpdate(cmd.Context(), candidate, preparedRelease, cfg.DataDir, cfg.RunFilePath, pid, installer)
			} else {
				result, err = sqlite.RestoreHostUpdate(cmd.Context(), candidate, cfg.DataDir, cfg.RunFilePath, pid, installer)
			}
			if err != nil {
				return err
			}
			return writeJSON(cmd.OutOrStdout(), result)
		},
	}
	restore.Flags().IntVar(&pid, "pid", 0, "Exact candidate child process observed by the desktop")
	restore.Flags().BoolVar(&installer, "installer", false, "Use the installer's inherited lock")
	restore.Flags().StringVar(&preparedRelease, "prepared-release", "", "Restore release selection before the candidate opened SQLite")
	parent.AddCommand(prepare, markJSON(restore))
	return parent
}

func unverifiedHostNotice(candidate string) string {
	notice := "No prior ready host release was verified. A database copy will be saved if migration is required. "
	if selected, err := sqlite.SelectedHostExecutable(candidate); err != nil || selected == "" {
		return notice + "Automatic recovery is unavailable."
	}
	return notice + "The database cannot be restored automatically, but the previous release can still be restarted if the update fails before it opens the database."
}

func (c *commandContext) previousHostRelease(ctx context.Context, dataDir, candidate string) (string, int) {
	status, err := c.inspectDaemon(ctx)
	if err != nil || status.State != stateReady || status.ExecutablePath == "" || status.build.Identity == "" {
		return "", 0
	}
	canonicalData, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return "", 0
	}
	servedData, err := filepath.EvalSymlinks(status.workingDirectory)
	if err != nil || servedData != canonicalData {
		return "", 0
	}
	prior, err := sqlite.PreviousHostExecutable(candidate, status.ExecutablePath)
	if err == nil && prior != "" && c.matchesHostBuild(ctx, prior, status.build.Identity) {
		return prior, status.PID
	}
	prior, err = sqlite.PreviouslyServingHostExecutable(candidate, status.ExecutablePath, status.PID)
	if err == nil && prior != "" && c.matchesHostBuild(ctx, prior, status.build.Identity) {
		return prior, status.PID
	}
	return "", 0
}

func (c *commandContext) matchesHostBuild(ctx context.Context, executable, build string) bool {
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	output, err := c.deps.CommandOutput(probeCtx, executable, "version", "--json")
	if err != nil {
		return false
	}
	var version struct {
		Commit string `json:"commit"`
	}
	if err := json.Unmarshal(output, &version); err != nil {
		return false
	}
	if version.Commit == build {
		return true
	}
	if len(version.Commit) != 12 || (len(build) != 40 && len(build) != 64) {
		return false
	}
	_, err = hex.DecodeString(build)
	return err == nil && strings.HasPrefix(build, version.Commit)
}
